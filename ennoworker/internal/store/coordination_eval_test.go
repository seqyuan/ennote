package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func evalCommitmentFixture(t *testing.T) (*CoordinationRepo, string) {
	t.Helper()
	db, err := OpenCoordination(filepath.Join(t.TempDir(), "coordination.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	repo := NewCoordinationRepo(db)
	ctx := context.Background()
	c := domain.Commitment{
		ID: "c1", SessionID: "s1", Title: "goal", Acceptance: "all tests green",
		State: domain.CommitmentAccepted, AutoContinuation: true, CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.CreateCommitment(ctx, c))
	return repo, "c1"
}

// TestEvalTokenCeilingCAS pins the AdmitModelCall-style ceiling on the Commitment
// management plane: cumulative reservation, fail-closed over the ceiling, re-plan
// reset on a changed goal digest, and restart persistence (no free rides).
func TestEvalTokenCeilingCAS(t *testing.T) {
	repo, id := evalCommitmentFixture(t)
	ctx := context.Background()
	const ceiling = 1000

	require.NoError(t, repo.AdmitEvalTokens(ctx, id, "goal-1", 400, ceiling))
	require.NoError(t, repo.AdmitEvalTokens(ctx, id, "goal-1", 400, ceiling))
	err := repo.AdmitEvalTokens(ctx, id, "goal-1", 400, ceiling)
	assert.ErrorIs(t, err, ErrEvalBudgetExceeded, "cumulative spend over the ceiling fails closed")

	// A new goal revision resets the counter rather than inheriting exhaustion.
	require.NoError(t, repo.AdmitEvalTokens(ctx, id, "goal-2", 900, ceiling))

	err = repo.AdmitEvalTokens(ctx, "missing", "goal-1", 1, ceiling)
	assert.ErrorIs(t, err, ErrCommitmentNotFound)
}

func TestEvalTokensSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "coordination.db")
	db, err := OpenCoordination(path)
	require.NoError(t, err)
	repo := NewCoordinationRepo(db)
	ctx := context.Background()
	require.NoError(t, repo.CreateCommitment(ctx, domain.Commitment{
		ID: "c1", SessionID: "s1", Title: "goal", Acceptance: "x",
		State: domain.CommitmentAccepted, CreatedAt: time.Now().UTC(),
	}))
	require.NoError(t, repo.AdmitEvalTokens(ctx, "c1", "goal-1", 700, 1000))
	require.NoError(t, db.Close())

	reopened, err := OpenCoordination(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	var spent int64
	var digest string
	require.NoError(t, reopened.QueryRow(`SELECT eval_tokens_spent, eval_goal_digest FROM commitments WHERE id='c1'`).Scan(&spent, &digest))
	assert.Equal(t, int64(700), spent, "restart must not reset the eval budget")
	assert.Equal(t, "goal-1", digest)
	// Only 300 left under the ceiling after restart.
	assert.ErrorIs(t, NewCoordinationRepo(reopened).AdmitEvalTokens(ctx, "c1", "goal-1", 400, 1000), ErrEvalBudgetExceeded)
}

// TestLastEvalRoundTrip pins the evaluator's only persisted output and the opt-in
// filter: last_eval round-trips as JSON, and only accepted opt-in Commitments are
// returned for evaluation.
func TestLastEvalRoundTrip(t *testing.T) {
	repo, id := evalCommitmentFixture(t)
	ctx := context.Background()

	got, err := repo.GetCommitment(ctx, id)
	require.NoError(t, err)
	assert.True(t, got.AutoContinuation)
	assert.Nil(t, got.LastEval, "unevaluated commitment has no last_eval")

	eval := domain.GoalEvaluation{
		Kind: domain.GoalEvalBlocked, Blocker: domain.GoalBlockerGoalNotMetYet,
		Evidence:     []domain.GoalEvidenceRef{{Source: "verdict:producer", Ref: "holds"}},
		AssignmentID: "asg-1", Status: domain.GoalEvalOK, InputTokens: 5000, OutputTokens: 80,
		EvaluatedAt: time.Now().UTC().Truncate(time.Millisecond),
	}
	require.NoError(t, repo.WriteLastEval(ctx, id, eval))
	got, err = repo.GetCommitment(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, got.LastEval)
	var roundTripped domain.GoalEvaluation
	require.NoError(t, json.Unmarshal(got.LastEval, &roundTripped))
	assert.Equal(t, domain.GoalBlockerGoalNotMetYet, roundTripped.Blocker)
	assert.Equal(t, 5000, roundTripped.InputTokens)

	assert.ErrorIs(t, repo.WriteLastEval(ctx, "missing", eval), ErrCommitmentNotFound)

	// The opt-in filter excludes non-opt-in and non-accepted commitments.
	require.NoError(t, repo.CreateCommitment(ctx, domain.Commitment{
		ID: "c2", SessionID: "s1", Title: "no opt-in", Acceptance: "y",
		State: domain.CommitmentAccepted, CreatedAt: time.Now().UTC(),
	}))
	require.NoError(t, repo.CreateCommitment(ctx, domain.Commitment{
		ID: "c3", SessionID: "s1", Title: "proposed", Acceptance: "z",
		State: domain.CommitmentProposed, AutoContinuation: true, CreatedAt: time.Now().UTC(),
	}))
	candidates, err := repo.ListAutoContinuationCommitments(ctx, "s1")
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	assert.Equal(t, "c1", candidates[0].ID)

	// A different session is not scanned.
	other, err := repo.ListAutoContinuationCommitments(ctx, "s2")
	require.NoError(t, err)
	assert.Empty(t, other)
}
