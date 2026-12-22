package store_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// completeNode0 puts the fixture's single node into the terminal state a finished
// loop task reads, so a back-edge reset has something to reset.
func completeNode0(t *testing.T, repo *store.AgentFlowRunRepo, runID string) {
	t.Helper()
	_, err := repo.UpdateNode(context.Background(), runID, store.NodeUpdate{
		TaskIndex: 0, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeCompleted,
	})
	require.NoError(t, err)
}

func resetNode0() []store.NodeUpdate {
	cleared := json.RawMessage(`{}`)
	return []store.NodeUpdate{{
		TaskIndex: 0, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeCompleted},
		SetState: domain.FlowNodePending, AcceptanceVerdict: &cleared, ClearErrorCode: true,
	}}
}

// The counter and the loop-path reset are one transaction: after a back-edge both
// the durable round count and the pending node are present together.
func TestCommitConvergenceRoundPersistsCounterAndResetsTogether(t *testing.T) {
	ctx := context.Background()
	repo, runID := epochFixture(t)
	completeNode0(t, repo, runID)
	owner, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	live := domain.WithOrchestratorEpoch(ctx, owner)

	require.NoError(t, repo.CommitConvergenceRound(live, runID, map[string]int{"revise\x00reviewers": 1}, resetNode0()))

	rounds, err := repo.GetConvergenceRounds(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, 1, rounds["revise\x00reviewers"])
	node, err := repo.GetNode(ctx, runID, 0)
	require.NoError(t, err)
	assert.Equal(t, domain.FlowNodePending, node.TerminalState)
}

// A superseded owner's counter write matches no row, and the rollback keeps the
// node reset from landing either: neither half of the commit survives.
func TestCommitConvergenceRoundRefusesSupersededOwnerAtomically(t *testing.T) {
	ctx := context.Background()
	repo, runID := epochFixture(t)
	completeNode0(t, repo, runID)
	owner, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	_, err = repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	stale := domain.WithOrchestratorEpoch(ctx, owner)

	err = repo.CommitConvergenceRound(stale, runID, map[string]int{"loop": 1}, resetNode0())
	require.Error(t, err)

	rounds, err := repo.GetConvergenceRounds(ctx, runID)
	require.NoError(t, err)
	assert.Empty(t, rounds, "the superseded owner must not have counted a round")
	node, err := repo.GetNode(ctx, runID, 0)
	require.NoError(t, err)
	assert.Equal(t, domain.FlowNodeCompleted, node.TerminalState,
		"the superseded owner must not have reset the node either")
}

// A hard failure on a node reset rolls the counter back too. This is the window the
// two-write version left open: the counter advanced while the loop path stayed
// terminal, so the flow spun to convergence_exceeded without re-running the loop.
func TestCommitConvergenceRoundRollsBackCounterWhenAResetFails(t *testing.T) {
	ctx := context.Background()
	repo, runID := epochFixture(t)
	completeNode0(t, repo, runID)
	owner, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	live := domain.WithOrchestratorEpoch(ctx, owner)
	// Force the node UPDATE to abort mid-transaction; the counter UPDATE on the flow
	// row already ran, so only a rollback can keep it from persisting.
	_, err = repo.DB.Exec(`CREATE TRIGGER abort_reset BEFORE UPDATE ON run_agent_flow_nodes
		WHEN NEW.task_index=0 BEGIN SELECT RAISE(ABORT, 'reset blocked'); END;`)
	require.NoError(t, err)

	err = repo.CommitConvergenceRound(live, runID, map[string]int{"loop": 1}, resetNode0())
	require.Error(t, err)

	rounds, err := repo.GetConvergenceRounds(ctx, runID)
	require.NoError(t, err)
	assert.Empty(t, rounds, "the counter must roll back when a reset fails")
	node, err := repo.GetNode(ctx, runID, 0)
	require.NoError(t, err)
	assert.Equal(t, domain.FlowNodeCompleted, node.TerminalState, "the node must not be reset either")
}

// A node whose CAS lost (already reset by another rule sharing the path) is benign:
// the counter still persists and the commit succeeds.
func TestCommitConvergenceRoundTreatsALostNodeCASAsBenign(t *testing.T) {
	ctx := context.Background()
	repo, runID := epochFixture(t)
	// node 0 stays pending, so the reset's CAS (expects completed) matches no row.
	owner, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	live := domain.WithOrchestratorEpoch(ctx, owner)

	require.NoError(t, repo.CommitConvergenceRound(live, runID, map[string]int{"loop": 1}, resetNode0()),
		"a lost node CAS is benign, not a commit failure")

	rounds, err := repo.GetConvergenceRounds(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, 1, rounds["loop"], "the counter still persists when a reset's CAS lost")
}
