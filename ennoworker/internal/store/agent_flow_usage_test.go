package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// usageFixture is a flow with no child substrate rows at all. The child provider is
// a seam: billing must not depend on it having reserved a budget row.
func usageFixture(t *testing.T) (*store.AgentFlowRunRepo, string, string) {
	t.Helper()
	repo, runID := epochFixture(t)
	return repo, runID, "child-usage-1"
}

// The crash window this closes: billing committed, the checkpoint did not. Recovery
// folds the same terminal child again and must add nothing.
func TestFoldChildUsageBillsExactlyOnce(t *testing.T) {
	ctx := context.Background()
	repo, runID, childID := usageFixture(t)

	total, err := repo.FoldChildUsage(ctx, runID, childID, 1200)
	require.NoError(t, err)
	assert.Equal(t, int64(1200), total)

	// Replay: a recovery, a second fold, or another orchestrator that lost the CAS.
	total, err = repo.FoldChildUsage(ctx, runID, childID, 1200)
	require.NoError(t, err)
	assert.Equal(t, int64(1200), total, "a replayed fold must not charge the same tokens twice")

	run, err := repo.GetRun(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, int64(1200), run.TotalTokensUsed)

	// A different child is a different charge.
	total, err = repo.FoldChildUsage(ctx, runID, "child-usage-2", 300)
	require.NoError(t, err)
	assert.Equal(t, int64(1500), total, "a second child is a second charge")
}

// The same child id in a different flow is a different charge: the record is keyed
// by (flow, child), not by child alone.
func TestFoldChildUsageIsScopedToItsFlow(t *testing.T) {
	ctx := context.Background()
	repo, runID, childID := usageFixture(t)
	_, err := repo.FoldChildUsage(ctx, runID, childID, 500)
	require.NoError(t, err)

	other := "flow-run-epoch-other"
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = repo.DB.ExecContext(ctx, `INSERT INTO run_agent_flow
		(run_id,session_id,project_id,flow_version_id,manifest_digest,inputs_json,state,total_tokens_used,created_at,updated_at,definition_json,config_digest)
		SELECT ?,session_id,project_id,flow_version_id,manifest_digest,inputs_json,'running',0,?,?,definition_json,config_digest
		FROM run_agent_flow WHERE run_id=?`, other, now, now, runID)
	require.NoError(t, err)

	total, err := repo.FoldChildUsage(ctx, other, childID, 500)
	require.NoError(t, err)
	assert.Equal(t, int64(500), total, "another flow billing the same child id is its own charge")
}

// The claim and the increment share one transaction: a refused increment must leave
// no record, or the child could never be billed at all.
func TestFoldChildUsageRefusedIncrementLeavesNoRecord(t *testing.T) {
	ctx := context.Background()
	repo, runID, childID := usageFixture(t)
	owner, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	newer, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)

	_, err = repo.FoldChildUsage(domain.WithOrchestratorEpoch(ctx, owner), runID, childID, 900)
	assert.Error(t, err, "a superseded orchestrator must not bill")

	var records int
	require.NoError(t, repo.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM flow_child_usage WHERE flow_run_id=? AND child_run_id=?`,
		runID, childID).Scan(&records))
	assert.Equal(t, 0, records, "the refused transaction must not leave the child marked as billed")

	// The live owner can still bill it.
	total, err := repo.FoldChildUsage(domain.WithOrchestratorEpoch(ctx, newer), runID, childID, 900)
	require.NoError(t, err)
	assert.Equal(t, int64(900), total)
}
