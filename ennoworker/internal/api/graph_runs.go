package api

import (
	"database/sql"
	"net/http"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
)

// graphRunDetail is one Graph Run with its task checkpoints and the frozen
// flow version number, for the session activity panel.
type graphRunDetail struct {
	Run         *domain.RunAgentFlow       `json:"run"`
	Nodes       []*domain.RunAgentFlowNode `json:"nodes"`
	FlowVersion int                        `json:"flowVersion"`
	// InheritedUsage is present only for a forked run: the token spend of the
	// copied ancestor checkpoints, which the fork's own totalTokensUsed excludes.
	// Available is false when the source run cannot be read, so the UI shows
	// "inherited usage unavailable" rather than a misleading zero.
	InheritedUsage *inheritedUsage `json:"inheritedUsage,omitempty"`
}

// inheritedUsage is the read-time projection of a forked run's inherited spend.
// ByHandle keys the copied ancestor task handle to the tokens its source children
// consumed; TotalTokens is their sum.
type inheritedUsage struct {
	Available   bool             `json:"available"`
	TotalTokens int64            `json:"totalTokens"`
	ByHandle    map[string]int64 `json:"byHandle,omitempty"`
}

// sessionGraphRunRepo opens the owning Session database for a session-scoped
// Graph Runs handler.
func (s *Server) sessionGraphRunRepo(w http.ResponseWriter, r *http.Request) (*sql.DB, *store.AgentFlowRunRepo, bool) {
	if s.SessionStores == nil {
		writeError(w, r, http.StatusServiceUnavailable, "session_store_unavailable", "session store is unavailable", true)
		return nil, nil, false
	}
	if _, err := s.SessionStores.FindByID(r.Context(), r.PathValue("sessionID")); err != nil {
		writeError(w, r, http.StatusNotFound, "session_not_found", "session not found", false)
		return nil, nil, false
	}
	db, err := s.SessionStores.OpenSession(r.Context(), r.PathValue("sessionID"))
	if err != nil {
		writeError(w, r, http.StatusNotFound, "session_not_found", "session not found", false)
		return nil, nil, false
	}
	return db, &store.AgentFlowRunRepo{DB: db}, true
}

// loadSessionGraphRun loads one flow run and verifies it belongs to the
// requested Session (fail-closed on cross-Session reads).
func (s *Server) loadSessionGraphRun(w http.ResponseWriter, r *http.Request,
	repo *store.AgentFlowRunRepo) (*domain.RunAgentFlow, bool) {
	run, err := repo.GetRun(r.Context(), r.PathValue("runID"))
	if err != nil || run.SessionID != r.PathValue("sessionID") {
		writeError(w, r, http.StatusNotFound, "graph_run_not_found", "graph run not found in this session", false)
		return nil, false
	}
	return run, true
}

// listSessionGraphRuns returns the Session's Graph Runs, newest first.
func (s *Server) listSessionGraphRuns(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := s.sessionGraphRunRepo(w, r)
	if !ok {
		return
	}
	runs, err := repo.ListSessionRuns(r.Context(), r.PathValue("sessionID"), 50)
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	if runs == nil {
		runs = []*domain.RunAgentFlow{}
	}
	// One extra query for the whole page, not one per run: the card needs the
	// unverified marker without expanding the run and loading its nodes.
	pageIDs := make([]string, 0, len(runs))
	for _, run := range runs {
		pageIDs = append(pageIDs, run.RunID)
	}
	summaries, err := repo.AcceptanceSummaries(r.Context(), pageIDs)
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	for _, run := range runs {
		run.Acceptance = summaries[run.RunID]
	}
	writeData(w, http.StatusOK, runs)
}

// getSessionGraphRun returns one run plus its task checkpoints and the frozen
// flow version number.
func (s *Server) getSessionGraphRun(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := s.sessionGraphRunRepo(w, r)
	if !ok {
		return
	}
	run, ok := s.loadSessionGraphRun(w, r, repo)
	if !ok {
		return
	}
	nodes, err := repo.ListNodes(r.Context(), run.RunID)
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	if nodes == nil {
		nodes = []*domain.RunAgentFlowNode{}
	}
	version, err := (&store.OrchestratorStore{Runs: repo}).GetVersion(r.Context(), run.FlowVersionID)
	flowVersion := 0
	if err == nil {
		flowVersion = version.Version
	}
	summary, err := repo.AcceptanceSummary(r.Context(), run.RunID)
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	run.Acceptance = summary
	detail := graphRunDetail{Run: run, Nodes: nodes, FlowVersion: flowVersion}
	if run.ForkedFromRunID != "" {
		byHandle, available, err := repo.InheritedNodeUsage(r.Context(), run)
		if err != nil {
			writeInternal(w, r, err)
			return
		}
		projection := &inheritedUsage{Available: available, ByHandle: byHandle}
		for _, tokens := range byHandle {
			projection.TotalTokens += tokens
		}
		detail.InheritedUsage = projection
	}
	writeData(w, http.StatusOK, detail)
}

// cancelSessionGraphRun requests flow cancellation: the orchestrator's poll
// observes the cancel flag and hard-cancels remaining children. Active child
// Runs are cancelled immediately so their settlement is visible to the poll.
func (s *Server) cancelSessionGraphRun(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := s.sessionGraphRunRepo(w, r)
	if !ok {
		return
	}
	run, ok := s.loadSessionGraphRun(w, r, repo)
	if !ok {
		return
	}
	if run.State.Terminal() {
		writeData(w, http.StatusOK, run)
		return
	}
	if err := repo.SetCancelRequested(r.Context(), run.RunID); err != nil {
		writeInternal(w, r, err)
		return
	}
	if s.Control != nil {
		nodes, listErr := repo.ListNodes(r.Context(), run.RunID)
		if listErr == nil {
			for _, node := range nodes {
				if node.TerminalState == domain.FlowNodeRunning && node.ChildRunID != "" {
					_ = s.Control.Cancel(r.Context(), node.ChildRunID)
				}
			}
		}
	}
	writeData(w, http.StatusOK, run)
}

// resumeSessionGraphRun resets a cancelled/failed run to pending and restarts
// its orchestrator on the Worker lifetime context.
func (s *Server) resumeSessionGraphRun(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := s.sessionGraphRunRepo(w, r)
	if !ok {
		return
	}
	run, ok := s.loadSessionGraphRun(w, r, repo)
	if !ok {
		return
	}
	resumed, err := repo.ResumeFlowRun(r.Context(), run.RunID)
	if err != nil {
		writeError(w, r, http.StatusConflict, "graph_run_resume_failed", err.Error(), false)
		return
	}
	if s.GraphRunResume != nil {
		if err := s.GraphRunResume(r.Context(), repo.DB, r.PathValue("sessionID"), run.RunID); err != nil {
			writeError(w, r, http.StatusInternalServerError, "graph_run_resume_failed", err.Error(), false)
			return
		}
	}
	writeData(w, http.StatusOK, resumed)
}

// forkSessionGraphRun creates a NEW run forked from a terminal run's checkpoint,
// replaying from fromTask (inclusive). The source run stays read-only; the fork
// lands in the same Session. The body carries fromTask and an optional toRevision
// (another published revision of the SAME Graph, which carries only the checkpoints
// whose frozen execution identity is unchanged). vars/inputs overrides are
// deliberately not offered: an ancestor's goal was resolved against the frozen
// inputs, so changing them while inheriting its completed state would break the
// audit chain the fork exists to preserve.
// An optional Idempotency-Key header makes a client retry return the original
// fork instead of creating a duplicate; without it, concurrent forks stay
// independent.
func (s *Server) forkSessionGraphRun(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := s.sessionGraphRunRepo(w, r)
	if !ok {
		return
	}
	run, ok := s.loadSessionGraphRun(w, r, repo)
	if !ok {
		return
	}
	var body struct {
		FromTask   string `json:"fromTask"`
		ToRevision string `json:"toRevision"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.FromTask == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "fork_task_unknown", "fromTask is required", false)
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if r.Header.Get("Idempotency-Key") != "" && !validForkIdempotencyKey(idempotencyKey) {
		writeError(w, r, http.StatusUnprocessableEntity, "fork_idempotency_key_invalid",
			"Idempotency-Key must be 1-128 characters without control characters", false)
		return
	}
	if s.GraphRunFork == nil {
		writeError(w, r, http.StatusServiceUnavailable, "graph_runner_unavailable", "Graph runner is unavailable", true)
		return
	}
	forked, err := s.GraphRunFork(r.Context(), run.ProjectID, run.SessionID, run.RunID,
		body.FromTask, strings.TrimSpace(body.ToRevision), idempotencyKey)
	if err != nil {
		switch code := domain.ErrorCodeOf(err); code {
		case domain.ErrorForkRunNotTerminal, domain.ErrorForkRevisionUnreadable, domain.ErrorForkIdempotencyConflict:
			writeError(w, r, http.StatusConflict, string(code), err.Error(), false)
		case domain.ErrorForkTaskUnknown:
			writeError(w, r, http.StatusUnprocessableEntity, string(code), err.Error(), false)
		default:
			writeError(w, r, http.StatusConflict, "graph_run_fork_failed", err.Error(), false)
		}
		return
	}
	writeData(w, http.StatusCreated, forked)
}

// previewSessionGraphRunFork reports what a fork would carry and re-run, without
// creating anything. It is a GET because it writes nothing: the reader needs the
// cost before agreeing to it, and a report delivered with the created run arrives
// after the spend has started.
func (s *Server) previewSessionGraphRunFork(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := s.sessionGraphRunRepo(w, r)
	if !ok {
		return
	}
	run, ok := s.loadSessionGraphRun(w, r, repo)
	if !ok {
		return
	}
	fromTask := strings.TrimSpace(r.URL.Query().Get("fromTask"))
	if fromTask == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "fork_task_unknown", "fromTask is required", false)
		return
	}
	if s.GraphRunForkPreview == nil {
		writeError(w, r, http.StatusServiceUnavailable, "graph_runner_unavailable", "Graph runner is unavailable", true)
		return
	}
	preview, err := s.GraphRunForkPreview(r.Context(), run.ProjectID, run.SessionID, run.RunID,
		fromTask, strings.TrimSpace(r.URL.Query().Get("toRevision")))
	if err != nil {
		switch code := domain.ErrorCodeOf(err); code {
		case domain.ErrorForkRunNotTerminal, domain.ErrorForkRevisionUnreadable:
			writeError(w, r, http.StatusConflict, string(code), err.Error(), false)
		case domain.ErrorForkTaskUnknown:
			writeError(w, r, http.StatusUnprocessableEntity, string(code), err.Error(), false)
		default:
			writeError(w, r, http.StatusConflict, "graph_run_fork_preview_failed", err.Error(), false)
		}
		return
	}
	writeData(w, http.StatusOK, preview)
}

func validForkIdempotencyKey(key string) bool {
	if key == "" || len(key) > 128 {
		return false
	}
	for _, c := range key {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}
