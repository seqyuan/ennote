package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

func TestCoordinationLedgerRoundTrip(t *testing.T) {
	db, err := OpenCoordination(filepath.Join(t.TempDir(), "coordination.db"))
	if err != nil {
		t.Fatalf("open coordination: %v", err)
	}
	defer db.Close()
	repo := NewCoordinationRepo(db)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	c := domain.Commitment{
		ID:         "c1",
		ProjectID:  "p1",
		SessionID:  "s1",
		Title:      "ship the ledger",
		Acceptance: "all tests green",
		State:      domain.CommitmentProposed,
		CreatedAt:  now,
	}
	if err := repo.CreateCommitment(ctx, c); err != nil {
		t.Fatalf("create commitment: %v", err)
	}
	got, err := repo.GetCommitment(ctx, "c1")
	if err != nil {
		t.Fatalf("get commitment: %v", err)
	}
	if got.State != domain.CommitmentProposed || got.AcceptanceDigest == "" {
		t.Fatalf("unexpected commitment: %+v", got)
	}
	if got.ProjectID != "p1" || !got.CreatedAt.Equal(now) {
		t.Fatalf("round trip mismatch: %+v", got)
	}

	if err := repo.AcceptCommitment(ctx, "c1"); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := repo.AcceptCommitment(ctx, "c1"); !errors.Is(err, ErrCommitmentStateConflict) {
		t.Fatalf("re-accept want conflict, got %v", err)
	}
	if err := repo.AcceptCommitment(ctx, "missing"); !errors.Is(err, ErrCommitmentNotFound) {
		t.Fatalf("accept missing want not found, got %v", err)
	}

	a := domain.Assignment{
		ID:           "a1",
		CommitmentID: "c1",
		ProjectID:    "p1",
		SessionID:    "s1",
		Goal:         "run the suite",
		Acceptance:   "all tests green",
		Target:       domain.TargetRef{Kind: "run", ID: "run-1"},
		CreatedAt:    now,
	}
	if err := repo.CreateAssignment(ctx, a); err != nil {
		t.Fatalf("create assignment: %v", err)
	}
	bad := a
	bad.ID = "a-bad"
	bad.Target = domain.TargetRef{Kind: "galaxy", ID: "x"}
	if err := repo.CreateAssignment(ctx, bad); !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("invalid target want ErrInvalidTarget, got %v", err)
	}

	lease := domain.Lease{
		ID:             "l1",
		AssignmentID:   "a1",
		Source:         "standing-approval:1",
		Scope:          "workspace:read",
		ExpiresAt:      now.Add(time.Hour),
		RevocableEpoch: 1,
		Provenance:     "user",
		CreatedAt:      now,
	}
	if err := repo.CreateLease(ctx, lease); err != nil {
		t.Fatalf("create lease: %v", err)
	}
	if err := repo.CreateLease(ctx, domain.Lease{ID: "l2", AssignmentID: "missing", CreatedAt: now}); !errors.Is(err, ErrAssignmentNotFound) {
		t.Fatalf("lease on missing assignment want not found, got %v", err)
	}

	assignments, err := repo.ListAssignments(ctx, "c1")
	if err != nil || len(assignments) != 1 {
		t.Fatalf("list assignments: %v len=%d", err, len(assignments))
	}
	if assignments[0].LeaseID == nil || *assignments[0].LeaseID != "l1" {
		t.Fatalf("lease not pinned: %+v", assignments[0])
	}
	if assignments[0].Target.Kind != "run" || assignments[0].Target.ID != "run-1" {
		t.Fatalf("target mismatch: %+v", assignments[0].Target)
	}
	leases, err := repo.ListLeases(ctx, "a1")
	if err != nil || len(leases) != 1 {
		t.Fatalf("list leases: %v len=%d", err, len(leases))
	}
	if !leases[0].ExpiresAt.Equal(now.Add(time.Hour)) || leases[0].RevokedAt != nil {
		t.Fatalf("lease round trip mismatch: %+v", leases[0])
	}

	if err := repo.CloseCommitment(ctx, "c1", json.RawMessage("{}")); !errors.Is(err, ErrCommitmentEvidenceRequired) {
		t.Fatalf("close without evidence want required, got %v", err)
	}
	evidence := json.RawMessage(`{"report":"artifact-9"}`)
	if err := repo.CloseCommitment(ctx, "c1", evidence); err != nil {
		t.Fatalf("close: %v", err)
	}
	closed, err := repo.GetCommitment(ctx, "c1")
	if err != nil {
		t.Fatalf("get closed: %v", err)
	}
	if closed.State != domain.CommitmentClosed || closed.ClosedAt == nil {
		t.Fatalf("not closed: %+v", closed)
	}
	if string(closed.Evidence) != string(evidence) {
		t.Fatalf("evidence mismatch: %s", closed.Evidence)
	}
	if err := repo.DropCommitment(ctx, "c1"); !errors.Is(err, ErrCommitmentStateConflict) {
		t.Fatalf("drop closed want conflict, got %v", err)
	}

	list, err := repo.ListCommitments(ctx, "p1")
	if err != nil || len(list) != 1 {
		t.Fatalf("list commitments: %v len=%d", err, len(list))
	}
	if empty, err := repo.ListCommitments(ctx, "other"); err != nil || len(empty) != 0 {
		t.Fatalf("project filter: %v len=%d", err, len(empty))
	}
}
