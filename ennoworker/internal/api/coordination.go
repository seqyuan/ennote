package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
)

// errAssignmentTargetMismatch reports a target reference whose owning Session does
// not match the Assignment's denormalized session_id. It is a client error (409),
// not an internal failure: the dispatch would point at another Session's Run.
var errAssignmentTargetMismatch = errors.New("assignment target mismatch")

func (s *Server) registerCoordinationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/commitments", s.createCommitment)
	mux.HandleFunc("POST /v1/commitments/{commitmentID}/accept", s.acceptCommitment)
	mux.HandleFunc("POST /v1/commitments/{commitmentID}/drop", s.dropCommitment)
	mux.HandleFunc("POST /v1/commitments/{commitmentID}/close", s.closeCommitment)
	mux.HandleFunc("POST /v1/commitments/{commitmentID}/assignments", s.createAssignment)
	mux.HandleFunc("POST /v1/leases", s.createLease)
	mux.HandleFunc("GET /v1/board", s.getBoard)
}

func (s *Server) coordinationRepo() *store.CoordinationRepo {
	return store.NewCoordinationRepo(s.Coordination)
}

// writeCoordinationError maps the repo's sentinel errors to stable HTTP codes.
func writeCoordinationError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrCommitmentNotFound):
		writeError(w, r, http.StatusNotFound, "commitment_not_found", "Commitment not found", false)
	case errors.Is(err, store.ErrCommitmentStateConflict):
		writeError(w, r, http.StatusConflict, "commitment_state_conflict", "Commitment state does not allow this transition", false)
	case errors.Is(err, store.ErrCommitmentEvidenceRequired):
		writeError(w, r, http.StatusConflict, "commitment_evidence_required", "Closing a Commitment requires non-empty evidence", false)
	case errors.Is(err, store.ErrAssignmentNotFound):
		writeError(w, r, http.StatusNotFound, "assignment_not_found", "Assignment not found", false)
	case errors.Is(err, store.ErrInvalidTarget):
		writeError(w, r, http.StatusBadRequest, "invalid_target", "Assignment target kind must be run, flow or delegation", false)
	case errors.Is(err, errAssignmentTargetMismatch):
		writeError(w, r, http.StatusConflict, "assignment_target_mismatch", "Assignment target does not belong to the Session", false)
	default:
		writeInternal(w, r, err)
	}
}

func (s *Server) createCommitment(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID        string `json:"projectId"`
		SessionID        string `json:"sessionId"`
		Title            string `json:"title"`
		Acceptance       string `json:"acceptance"`
		AutoContinuation bool   `json:"autoContinuation"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.SessionID == "" || body.Title == "" || body.Acceptance == "" {
		writeError(w, r, http.StatusBadRequest, "invalid_input", "sessionId, title and acceptance are required", false)
		return
	}
	c := domain.Commitment{
		ID:               newID(),
		ProjectID:        body.ProjectID,
		SessionID:        body.SessionID,
		Title:            body.Title,
		Acceptance:       body.Acceptance,
		State:            domain.CommitmentProposed,
		AutoContinuation: body.AutoContinuation,
		CreatedAt:        time.Now().UTC(),
	}
	if err := s.coordinationRepo().CreateCommitment(r.Context(), c); err != nil {
		writeInternal(w, r, err)
		return
	}
	created, err := s.coordinationRepo().GetCommitment(r.Context(), c.ID)
	if err != nil {
		writeCoordinationError(w, r, err)
		return
	}
	writeData(w, http.StatusCreated, created)
}

func (s *Server) acceptCommitment(w http.ResponseWriter, r *http.Request) {
	s.transitionCommitment(w, r, s.coordinationRepo().AcceptCommitment)
}

func (s *Server) dropCommitment(w http.ResponseWriter, r *http.Request) {
	s.transitionCommitment(w, r, s.coordinationRepo().DropCommitment)
}

func (s *Server) transitionCommitment(w http.ResponseWriter, r *http.Request, transition func(context.Context, string) error) {
	id := r.PathValue("commitmentID")
	if err := transition(r.Context(), id); err != nil {
		writeCoordinationError(w, r, err)
		return
	}
	c, err := s.coordinationRepo().GetCommitment(r.Context(), id)
	if err != nil {
		writeCoordinationError(w, r, err)
		return
	}
	writeData(w, http.StatusOK, c)
}

func (s *Server) closeCommitment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("commitmentID")
	var body struct {
		Evidence json.RawMessage `json:"evidence"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if err := s.coordinationRepo().CloseCommitment(r.Context(), id, body.Evidence); err != nil {
		writeCoordinationError(w, r, err)
		return
	}
	c, err := s.coordinationRepo().GetCommitment(r.Context(), id)
	if err != nil {
		writeCoordinationError(w, r, err)
		return
	}
	writeData(w, http.StatusOK, c)
}

func (s *Server) createAssignment(w http.ResponseWriter, r *http.Request) {
	commitmentID := r.PathValue("commitmentID")
	var body struct {
		ProjectID  string           `json:"projectId"`
		SessionID  string           `json:"sessionId"`
		Goal       string           `json:"goal"`
		Acceptance string           `json:"acceptance"`
		Budget     json.RawMessage  `json:"budget"`
		Target     domain.TargetRef `json:"target"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	repo := s.coordinationRepo()
	if _, err := repo.GetCommitment(r.Context(), commitmentID); err != nil {
		writeCoordinationError(w, r, err)
		return
	}
	if body.SessionID == "" || body.Goal == "" || body.Target.ID == "" {
		writeError(w, r, http.StatusBadRequest, "invalid_input", "sessionId, goal and target.id are required", false)
		return
	}
	if len(body.Budget) == 0 {
		body.Budget = json.RawMessage("{}")
	}
	if err := s.validateAssignmentTarget(r.Context(), body.SessionID, body.Target); err != nil {
		writeCoordinationError(w, r, err)
		return
	}
	a := domain.Assignment{
		ID:           newID(),
		CommitmentID: commitmentID,
		ProjectID:    body.ProjectID,
		SessionID:    body.SessionID,
		Goal:         body.Goal,
		Acceptance:   body.Acceptance,
		Budget:       body.Budget,
		Target:       body.Target,
		Placement:    "local",
		CreatedAt:    time.Now().UTC(),
	}
	if err := repo.CreateAssignment(r.Context(), a); err != nil {
		writeCoordinationError(w, r, err)
		return
	}
	writeData(w, http.StatusCreated, a)
}

// validateAssignmentTarget confirms the referenced execution object lives in the
// Assignment's Session. It issues only SELECTs against the Session database.
func (s *Server) validateAssignmentTarget(ctx context.Context, sessionID string, target domain.TargetRef) error {
	switch target.Kind {
	case "run", "flow", "delegation":
	default:
		return store.ErrInvalidTarget
	}
	if s.SessionStores == nil {
		return nil
	}
	sessionDB, err := s.SessionStores.OpenSession(ctx, sessionID)
	if err != nil {
		return err
	}
	var owner string
	switch target.Kind {
	case "run", "flow":
		err = sessionDB.QueryRowContext(ctx, `SELECT session_id FROM agent_runs WHERE id = ?`, target.ID).Scan(&owner)
	case "delegation":
		err = sessionDB.QueryRowContext(ctx, `
			SELECT r.session_id FROM delegation_groups g
			JOIN agent_runs r ON r.id = g.parent_run_id WHERE g.id = ?`, target.ID).Scan(&owner)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return errAssignmentTargetMismatch
	}
	if err != nil {
		return err
	}
	if owner != sessionID {
		return errAssignmentTargetMismatch
	}
	return nil
}

func (s *Server) createLease(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AssignmentID   string    `json:"assignmentId"`
		Source         string    `json:"source"`
		Scope          string    `json:"scope"`
		ExpiresAt      time.Time `json:"expiresAt"`
		RevocableEpoch int       `json:"revocableEpoch"`
		Provenance     string    `json:"provenance"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.AssignmentID == "" {
		writeError(w, r, http.StatusBadRequest, "invalid_input", "assignmentId is required", false)
		return
	}
	l := domain.Lease{
		ID:             newID(),
		AssignmentID:   body.AssignmentID,
		Source:         body.Source,
		Scope:          body.Scope,
		ExpiresAt:      body.ExpiresAt,
		RevocableEpoch: body.RevocableEpoch,
		Provenance:     body.Provenance,
		CreatedAt:      time.Now().UTC(),
	}
	if err := s.coordinationRepo().CreateLease(r.Context(), l); err != nil {
		writeCoordinationError(w, r, err)
		return
	}
	writeData(w, http.StatusCreated, l)
}

// boardCard is one Commitment with its read-time derivation and target chain.
type boardCard struct {
	Commitment           domain.Commitment    `json:"commitment"`
	Blocker              string               `json:"blocker"`
	BoardBucket          domain.BoardBucket   `json:"boardBucket"`
	AttentionKind        domain.AttentionKind `json:"attentionKind"`
	Assignments          []domain.Assignment  `json:"assignments"`
	ClosingRequiresHuman bool                 `json:"closingRequiresHuman"`
}

type boardPage struct {
	Items []boardCard `json:"items"`
}

func (s *Server) getBoard(w http.ResponseWriter, r *http.Request) {
	projectID := r.URL.Query().Get("projectId")
	repo := s.coordinationRepo()
	commitments, err := repo.ListCommitments(r.Context(), projectID)
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	page := boardPage{Items: []boardCard{}}
	for _, c := range commitments {
		assignments, err := repo.ListAssignments(r.Context(), c.ID)
		if err != nil {
			writeInternal(w, r, err)
			return
		}
		if assignments == nil {
			assignments = []domain.Assignment{}
		}
		derives := make([]domain.DeriveOutput, 0, len(assignments))
		for _, a := range assignments {
			out, err := s.deriveAssignment(r.Context(), a)
			if err != nil {
				writeInternal(w, r, err)
				return
			}
			derives = append(derives, out)
		}
		aggregate := aggregateDerive(c.State, derives)
		page.Items = append(page.Items, boardCard{
			Commitment:           c,
			Blocker:              aggregate.Blocker,
			BoardBucket:          aggregate.BoardBucket,
			AttentionKind:        aggregate.AttentionKind,
			Assignments:          assignments,
			ClosingRequiresHuman: aggregate.ClosingRequiresHuman,
		})
	}
	writeData(w, http.StatusOK, page)
}

// deriveAssignment reads the target's persisted facts from its Session database
// (SELECT only) and folds them through the pure domain.Derive mapping.
func (s *Server) deriveAssignment(ctx context.Context, a domain.Assignment) (domain.DeriveOutput, error) {
	if s.SessionStores == nil {
		return domain.Derive(domain.DeriveInput{State: domain.CommitmentAccepted}), nil
	}
	sessionDB, err := s.SessionStores.OpenSession(ctx, a.SessionID)
	if err != nil {
		return domain.DeriveOutput{}, err
	}
	in := domain.DeriveInput{}
	switch a.Target.Kind {
	case "flow":
		repo := &store.AgentFlowRunRepo{DB: sessionDB}
		run, err := repo.GetRun(ctx, a.Target.ID)
		if err != nil {
			return domain.DeriveOutput{}, err
		}
		nodes, err := repo.ListNodes(ctx, a.Target.ID)
		if err != nil {
			return domain.DeriveOutput{}, err
		}
		in.Terminal = run.State.Terminal()
		in.TargetFailed = run.State != domain.FlowStateCompleted
		for _, n := range nodes {
			if n.ErrorCode != "" {
				in.NodeErrorCodes = append(in.NodeErrorCodes, n.ErrorCode)
			}
			if len(n.Acceptance) > 0 {
				in.Verdicts = append(in.Verdicts, domain.AcceptanceResultFromVerdict(n.AcceptanceVerdict))
			}
		}
	case "run":
		repo := &store.RunRepo{DB: sessionDB}
		run, err := repo.Get(ctx, a.Target.ID)
		if err != nil {
			return domain.DeriveOutput{}, err
		}
		in.Terminal = run.Status.Terminal()
		in.TargetFailed = run.Status != domain.RunSucceeded
	case "delegation":
		repo := &store.DelegationRepo{DB: sessionDB}
		inspection, err := repo.Inspect(ctx, a.Target.ID)
		if err != nil {
			return domain.DeriveOutput{}, err
		}
		in.Terminal, in.TargetFailed, in.SubmitStatus, in.SubmitBlocker = delegationFacts(inspection)
	default:
		return domain.DeriveOutput{}, store.ErrInvalidTarget
	}
	return domain.Derive(in), nil
}

// delegationFacts normalizes the latest attempt across a group's items into the
// terminal facts Derive judges. With no attempt dispatched the target is still
// active; a failed/cancelled/interrupted/unauthorized attempt is a failure.
func delegationFacts(inspection *domain.DelegationInspection) (terminal, failed bool, status domain.SubmitStatus, blocker domain.SubmitBlocker) {
	var latest *domain.DelegationAttemptSummary
	for i := range inspection.Items {
		for j := range inspection.Items[i].Attempts {
			attempt := &inspection.Items[i].Attempts[j]
			if attempt.AttemptID == "" {
				continue
			}
			if latest == nil || attempt.Generation >= latest.Generation {
				latest = attempt
			}
		}
	}
	if latest == nil {
		return false, false, "", ""
	}
	terminal = latest.Status.Terminal()
	switch latest.Status {
	case domain.DelegationAttemptFailed, domain.DelegationAttemptCancelled,
		domain.DelegationAttemptInterrupted, domain.DelegationAttemptNotAuthorized:
		failed = true
	}
	if latest.Result != nil {
		status = latest.Result.Status
		blocker = latest.Result.Blocker
	}
	return terminal, failed, status, blocker
}

// aggregateDerive folds a Commitment's per-Assignment derivations into one card.
// Priority is needs_me > active > scheduled > done; the first Assignment reaching
// the highest-priority bucket supplies the card's blocker and attention kind. A
// Commitment with no Assignment is done once closed/dropped, otherwise active.
func aggregateDerive(state domain.CommitmentState, derives []domain.DeriveOutput) domain.DeriveOutput {
	if len(derives) == 0 {
		if state == domain.CommitmentClosed || state == domain.CommitmentDropped {
			return domain.DeriveOutput{BoardBucket: domain.BoardDone, ClosingRequiresHuman: true}
		}
		return domain.DeriveOutput{BoardBucket: domain.BoardActive, ClosingRequiresHuman: true}
	}
	priority := map[domain.BoardBucket]int{
		domain.BoardNeedsMe:   0,
		domain.BoardActive:    1,
		domain.BoardScheduled: 2,
		domain.BoardDone:      3,
	}
	best := derives[0]
	for _, d := range derives[1:] {
		if priority[d.BoardBucket] < priority[best.BoardBucket] {
			best = d
		}
	}
	return best
}
