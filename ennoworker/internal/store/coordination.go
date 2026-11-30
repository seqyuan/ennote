package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/seqyuan/ennote/ennoworker/coordinationmigrations"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	_ "modernc.org/sqlite"
)

// Coordination ledger errors. The API layer maps these to stable error codes.
var (
	ErrCommitmentNotFound         = errors.New("commitment not found")
	ErrCommitmentStateConflict    = errors.New("commitment state conflict")
	ErrCommitmentEvidenceRequired = errors.New("commitment evidence required")
	ErrAssignmentNotFound         = errors.New("assignment not found")
	ErrInvalidTarget              = errors.New("invalid assignment target")
	ErrEvalBudgetExceeded         = errors.New("goal evaluation token ceiling exceeded")
)

// OpenCoordination opens the authoritative coordination ledger. Unlike a
// projection, this file is not rebuildable: a migration failure is a hard error
// rather than a quarantine-and-rebuild, because losing it would lose human
// decisions and ownership that exist nowhere else.
func OpenCoordination(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	if err := coordinationmigrations.Apply(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply coordination migrations: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// CoordinationRepo persists Commitments, Assignments and Leases. It stores only
// management decisions and references; every board bucket is derived at read
// time by domain.Derive and never written here.
type CoordinationRepo struct {
	DB *sql.DB
}

func NewCoordinationRepo(db *sql.DB) *CoordinationRepo {
	return &CoordinationRepo{DB: db}
}

func (r *CoordinationRepo) CreateCommitment(ctx context.Context, c domain.Commitment) error {
	digest := c.AcceptanceDigest
	if digest == "" {
		sum := sha256.Sum256([]byte(c.Acceptance))
		digest = hex.EncodeToString(sum[:])
	}
	evidence := c.Evidence
	if len(evidence) == 0 {
		evidence = json.RawMessage("{}")
	}
	state := c.State
	if state == "" {
		state = domain.CommitmentProposed
	}
	autoContinuation := 0
	if c.AutoContinuation {
		autoContinuation = 1
	}
	_, err := r.DB.ExecContext(ctx, `
		INSERT INTO commitments (id, project_id, session_id, title, acceptance, acceptance_digest, state, evidence, created_at, closed_at, auto_continuation)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, nullableStr(c.ProjectID), c.SessionID, c.Title, c.Acceptance, digest, string(state),
		string(evidence), c.CreatedAt.UTC().Format(time.RFC3339Nano), coordinationNullableTime(c.ClosedAt), autoContinuation)
	return err
}

func (r *CoordinationRepo) GetCommitment(ctx context.Context, id string) (domain.Commitment, error) {
	row := r.DB.QueryRowContext(ctx, `
		SELECT id, project_id, session_id, title, acceptance, acceptance_digest, state, evidence, created_at, closed_at, auto_continuation, last_eval
		FROM commitments WHERE id = ?`, id)
	return scanCommitment(row)
}

func (r *CoordinationRepo) ListCommitments(ctx context.Context, projectID string) ([]domain.Commitment, error) {
	var rows *sql.Rows
	var err error
	if projectID == "" {
		rows, err = r.DB.QueryContext(ctx, `
			SELECT id, project_id, session_id, title, acceptance, acceptance_digest, state, evidence, created_at, closed_at, auto_continuation, last_eval
			FROM commitments ORDER BY created_at`)
	} else {
		rows, err = r.DB.QueryContext(ctx, `
			SELECT id, project_id, session_id, title, acceptance, acceptance_digest, state, evidence, created_at, closed_at, auto_continuation, last_eval
			FROM commitments WHERE project_id = ? ORDER BY created_at`, projectID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Commitment
	for rows.Next() {
		c, err := scanCommitment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// transition moves a Commitment to target only from one of allowed. A missing id
// is ErrCommitmentNotFound; a present id in a disallowed state is a conflict.
func (r *CoordinationRepo) transition(ctx context.Context, id string, target domain.CommitmentState, allowed ...domain.CommitmentState) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current string
	err = tx.QueryRowContext(ctx, `SELECT state FROM commitments WHERE id = ?`, id).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCommitmentNotFound
	}
	if err != nil {
		return err
	}
	ok := false
	for _, a := range allowed {
		if current == string(a) {
			ok = true
			break
		}
	}
	if !ok {
		return ErrCommitmentStateConflict
	}
	if _, err := tx.ExecContext(ctx, `UPDATE commitments SET state = ? WHERE id = ?`, string(target), id); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *CoordinationRepo) AcceptCommitment(ctx context.Context, id string) error {
	return r.transition(ctx, id, domain.CommitmentAccepted, domain.CommitmentProposed)
}

func (r *CoordinationRepo) DropCommitment(ctx context.Context, id string) error {
	return r.transition(ctx, id, domain.CommitmentDropped, domain.CommitmentProposed, domain.CommitmentAccepted)
}

func (r *CoordinationRepo) CloseCommitment(ctx context.Context, id string, evidence json.RawMessage) error {
	if !hasEvidence(evidence) {
		return ErrCommitmentEvidenceRequired
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current string
	err = tx.QueryRowContext(ctx, `SELECT state FROM commitments WHERE id = ?`, id).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCommitmentNotFound
	}
	if err != nil {
		return err
	}
	if current != string(domain.CommitmentAccepted) {
		return ErrCommitmentStateConflict
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx,
		`UPDATE commitments SET state = ?, evidence = ?, closed_at = ? WHERE id = ?`,
		string(domain.CommitmentClosed), string(evidence), now, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *CoordinationRepo) CreateAssignment(ctx context.Context, a domain.Assignment) error {
	switch a.Target.Kind {
	case "run", "flow", "delegation":
	default:
		return ErrInvalidTarget
	}
	budget := a.Budget
	if len(budget) == 0 {
		budget = json.RawMessage("{}")
	}
	placement := a.Placement
	if placement == "" {
		placement = "local"
	}
	_, err := r.DB.ExecContext(ctx, `
		INSERT INTO assignments (id, commitment_id, project_id, session_id, goal, acceptance, budget, lease_id, target_kind, target_id, placement, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?, ?)`,
		a.ID, a.CommitmentID, a.ProjectID, a.SessionID, a.Goal, a.Acceptance, string(budget),
		a.Target.Kind, a.Target.ID, placement, a.CreatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

func (r *CoordinationRepo) ListAssignments(ctx context.Context, commitmentID string) ([]domain.Assignment, error) {
	rows, err := r.DB.QueryContext(ctx, `
		SELECT id, commitment_id, project_id, session_id, goal, acceptance, budget, lease_id, target_kind, target_id, placement, created_at
		FROM assignments WHERE commitment_id = ? ORDER BY created_at`, commitmentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Assignment
	for rows.Next() {
		a, err := scanAssignment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CreateLease inserts the audit record and pins it onto its Assignment in one
// transaction. The Assignment must already exist (created with lease_id NULL).
func (r *CoordinationRepo) CreateLease(ctx context.Context, l domain.Lease) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM assignments WHERE id = ?`, l.AssignmentID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAssignmentNotFound
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO leases (id, assignment_id, source, scope, expires_at, revocable_epoch, revoked_at, provenance, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		l.ID, l.AssignmentID, l.Source, l.Scope, l.ExpiresAt.UTC().Format(time.RFC3339Nano),
		l.RevocableEpoch, coordinationNullableTime(l.RevokedAt), l.Provenance, l.CreatedAt.UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE assignments SET lease_id = ? WHERE id = ?`, l.ID, l.AssignmentID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrAssignmentNotFound
	}
	return tx.Commit()
}

func (r *CoordinationRepo) ListLeases(ctx context.Context, assignmentID string) ([]domain.Lease, error) {
	rows, err := r.DB.QueryContext(ctx, `
		SELECT id, assignment_id, source, scope, expires_at, revocable_epoch, revoked_at, provenance, created_at
		FROM leases WHERE assignment_id = ? ORDER BY created_at`, assignmentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Lease
	for rows.Next() {
		l, err := scanLease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ListAutoContinuationCommitments returns the opt-in subset the evaluator judges:
// accepted Commitments in a session with auto_continuation enabled.
func (r *CoordinationRepo) ListAutoContinuationCommitments(ctx context.Context, sessionID string) ([]domain.Commitment, error) {
	rows, err := r.DB.QueryContext(ctx, `
		SELECT id, project_id, session_id, title, acceptance, acceptance_digest, state, evidence, created_at, closed_at, auto_continuation, last_eval
		FROM commitments WHERE session_id = ? AND state = 'accepted' AND auto_continuation = 1 ORDER BY created_at`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Commitment
	for rows.Next() {
		c, err := scanCommitment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// AdmitEvalTokens reserves estimated input tokens against the per-goal-revision
// ceiling, an AdmitModelCall-style CAS on the Commitment management plane (cost
// is recorded here, never mixed into Run usage). A changed goal digest resets the
// counter (re-plan); exceeding the ceiling fails closed rather than silently
// trimming evidence to keep going.
func (r *CoordinationRepo) AdmitEvalTokens(ctx context.Context, id, goalDigest string, estimatedInput, ceiling int64) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var curDigest string
	var readSpent int64
	err = tx.QueryRowContext(ctx, `SELECT eval_goal_digest, eval_tokens_spent FROM commitments WHERE id = ?`, id).Scan(&curDigest, &readSpent)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCommitmentNotFound
	}
	if err != nil {
		return err
	}
	base := readSpent
	if curDigest != goalDigest {
		base = 0
	}
	if base+estimatedInput > ceiling {
		return ErrEvalBudgetExceeded
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE commitments SET eval_tokens_spent = ?, eval_goal_digest = ? WHERE id = ? AND eval_tokens_spent = ?`,
		base+estimatedInput, goalDigest, id, readSpent)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("goal evaluation token CAS conflict")
	}
	return tx.Commit()
}

// WriteLastEval persists the evaluator's only output on the management plane. It
// writes no execution fact and never touches session.db.
func (r *CoordinationRepo) WriteLastEval(ctx context.Context, id string, eval domain.GoalEvaluation) error {
	raw, err := json.Marshal(eval)
	if err != nil {
		return err
	}
	res, err := r.DB.ExecContext(ctx, `UPDATE commitments SET last_eval = ? WHERE id = ?`, string(raw), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrCommitmentNotFound
	}
	return nil
}

func scanCommitment(s rowScanner) (domain.Commitment, error) {
	var c domain.Commitment
	var projectID, closedAt, lastEval sql.NullString
	var state, evidence, createdAt string
	var autoContinuation int
	if err := s.Scan(&c.ID, &projectID, &c.SessionID, &c.Title, &c.Acceptance, &c.AcceptanceDigest,
		&state, &evidence, &createdAt, &closedAt, &autoContinuation, &lastEval); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Commitment{}, ErrCommitmentNotFound
		}
		return domain.Commitment{}, err
	}
	c.ProjectID = projectID.String
	c.State = domain.CommitmentState(state)
	c.Evidence = json.RawMessage(evidence)
	c.AutoContinuation = autoContinuation != 0
	if lastEval.Valid {
		c.LastEval = json.RawMessage(lastEval.String)
	}
	var err error
	if c.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return domain.Commitment{}, err
	}
	if closedAt.Valid {
		t, err := time.Parse(time.RFC3339Nano, closedAt.String)
		if err != nil {
			return domain.Commitment{}, err
		}
		c.ClosedAt = &t
	}
	return c, nil
}

func scanAssignment(s rowScanner) (domain.Assignment, error) {
	var a domain.Assignment
	var leaseID sql.NullString
	var budget, createdAt string
	if err := s.Scan(&a.ID, &a.CommitmentID, &a.ProjectID, &a.SessionID, &a.Goal, &a.Acceptance,
		&budget, &leaseID, &a.Target.Kind, &a.Target.ID, &a.Placement, &createdAt); err != nil {
		return domain.Assignment{}, err
	}
	a.Budget = json.RawMessage(budget)
	if leaseID.Valid {
		a.LeaseID = &leaseID.String
	}
	var err error
	if a.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return domain.Assignment{}, err
	}
	return a, nil
}

func scanLease(s rowScanner) (domain.Lease, error) {
	var l domain.Lease
	var revokedAt sql.NullString
	var expiresAt, createdAt string
	if err := s.Scan(&l.ID, &l.AssignmentID, &l.Source, &l.Scope, &expiresAt, &l.RevocableEpoch,
		&revokedAt, &l.Provenance, &createdAt); err != nil {
		return domain.Lease{}, err
	}
	var err error
	if l.ExpiresAt, err = time.Parse(time.RFC3339Nano, expiresAt); err != nil {
		return domain.Lease{}, err
	}
	if l.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return domain.Lease{}, err
	}
	if revokedAt.Valid {
		t, err := time.Parse(time.RFC3339Nano, revokedAt.String)
		if err != nil {
			return domain.Lease{}, err
		}
		l.RevokedAt = &t
	}
	return l, nil
}

func hasEvidence(evidence json.RawMessage) bool {
	if len(evidence) == 0 {
		return false
	}
	var v any
	if err := json.Unmarshal(evidence, &v); err != nil {
		return false
	}
	switch t := v.(type) {
	case nil:
		return false
	case map[string]any:
		return len(t) > 0
	case []any:
		return len(t) > 0
	case string:
		return t != ""
	default:
		return true
	}
}

func coordinationNullableTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}
