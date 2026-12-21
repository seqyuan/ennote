package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// epochFixture gives one meta-Run with one node, the minimum the flow-level
// writes need. The epoch starts at 0, exactly as a row written before migration
// 0020 reads.
func epochFixture(t *testing.T) (*store.AgentFlowRunRepo, string) {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	projects := &projectstore.Store{Root: filepath.Join(home, "projects")}
	project, _, err := projects.CreateWithWorkspace(ctx, domain.CreateProjectInput{Name: "Epoch", HostPath: t.TempDir()})
	require.NoError(t, err)
	sessions := sessionstore.NewManager(projects.Root, projects)
	t.Cleanup(func() { require.NoError(t, sessions.Close()) })
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: project.ID, Title: "Epoch"})
	require.NoError(t, err)
	db, err := sessions.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	runID := "flow-run-epoch"
	_, err = db.Exec(`INSERT INTO run_agent_flow
		(run_id,session_id,project_id,flow_version_id,manifest_digest,inputs_json,state,total_tokens_used,created_at,updated_at,definition_json,config_digest)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		runID, session.ID, project.ID, "flow@v000001", "manifest", "{}", "running", 0, now, now, "{}",
		"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO run_agent_flow_nodes (run_id,task_index,handle,terminal_state,created_at)
		VALUES (?,0,'task','pending',?)`, runID, now)
	require.NoError(t, err)
	// The anchor row shares the flow's id. SetAnchorRunning's guard joins through
	// it, so the fixture needs one. run_kind only has to satisfy the table's CHECK
	// constraint; SetAnchorRunning filters on id and status, never on kind.
	_, err = db.Exec(`INSERT INTO agent_runs
		(id,session_id,run_kind,status,parent_run_id,root_run_id,execution_depth,publish_mode,created_at)
		VALUES (?,?,'delegated_agent','running',?,?,1,'private_to_parent',?)`, runID, session.ID, runID, runID, now)
	require.NoError(t, err)
	return &store.AgentFlowRunRepo{DB: db}, runID
}

func TestAcquireOrchestratorEpochSupersedesThePreviousOwner(t *testing.T) {
	ctx := context.Background()
	repo, runID := epochFixture(t)

	first, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	second, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	require.NotEqual(t, first, second, "each owner must learn its own number")

	current, err := repo.OrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, second, current)

	stale := domain.WithOrchestratorEpoch(ctx, first)
	live := domain.WithOrchestratorEpoch(ctx, second)

	// Every flow-level write the orchestrator makes must refuse the stale token.
	_, err = repo.UpdateFlowState(stale, runID, domain.FlowStateCompleted, 10, "stale")
	assert.Error(t, err, "a superseded orchestrator must not conclude the flow")
	_, err = repo.AddTokenUsage(stale, runID, 500)
	assert.Error(t, err, "a superseded orchestrator must not bill the flow")
	assert.Error(t, repo.SetConvergenceRounds(stale, runID, map[string]int{"loop": 3}))
	_, err = repo.UpdateNode(stale, runID, store.NodeUpdate{
		TaskIndex: 0, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeRunning,
	})
	assert.Error(t, err, "a superseded orchestrator must not claim a node")

	// The live owner still writes, and the stale attempts changed nothing.
	_, err = repo.UpdateFlowState(live, runID, domain.FlowStateRunning, 0, "")
	require.NoError(t, err)
	run, err := repo.GetRun(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, domain.FlowStateRunning, run.State)
	assert.Equal(t, int64(0), run.TotalTokensUsed, "the stale token must not have billed anything")
}

func TestUpdateFlowStateKeepsAConclusion(t *testing.T) {
	ctx := context.Background()
	repo, runID := epochFixture(t)

	// A concluded flow keeps its conclusion: this is how a cancelled flow used to
	// be overwritten as completed.
	_, err := repo.UpdateFlowState(ctx, runID, domain.FlowStateCancelled, 7, "user stopped")
	require.NoError(t, err)
	_, err = repo.UpdateFlowState(ctx, runID, domain.FlowStateCompleted, 7, "late completion")
	assert.Error(t, err, "cancelled must not become completed")
	_, err = repo.UpdateFlowState(ctx, runID, domain.FlowStateRunning, 7, "")
	assert.Error(t, err, "a concluded flow must not return to running")

	run, err := repo.GetRun(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, domain.FlowStateCancelled, run.State)
	assert.Equal(t, "user stopped", run.TerminalReason)

	// Re-writing the SAME terminal state stays legal: crash recovery and a
	// repeated fold are idempotent, not conflicts.
	_, err = repo.UpdateFlowState(ctx, runID, domain.FlowStateCancelled, 9, "user stopped")
	require.NoError(t, err, "an idempotent re-write of the same conclusion must succeed")
	run, err = repo.GetRun(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, int64(9), run.TotalTokensUsed, "the idempotent re-write still records the ledger")
}

func TestFlowWritesWithoutAnEpochKeepTheirAuthority(t *testing.T) {
	ctx := context.Background()
	repo, runID := epochFixture(t)
	_, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)

	// An API handler or a migration carries no epoch. The guard must not turn
	// those into rejected writes: it scopes orchestrator writes, not all writes.
	_, err = repo.UpdateFlowState(ctx, runID, domain.FlowStateFailed, 3, "api")
	require.NoError(t, err)
	total, err := repo.AddTokenUsage(ctx, runID, 4)
	require.NoError(t, err)
	assert.Equal(t, int64(7), total)
	require.NoError(t, repo.SetConvergenceRounds(ctx, runID, map[string]int{"loop": 1}))
}

func TestResumeFlowRunSupersedesThePreviousOwner(t *testing.T) {
	ctx := context.Background()
	repo, runID := epochFixture(t)
	owner, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	_, err = repo.UpdateFlowState(ctx, runID, domain.FlowStateCancelled, 5, "user stopped")
	require.NoError(t, err)

	resumed, err := repo.ResumeFlowRun(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, domain.FlowStatePending, resumed.State)

	// Resume takes ownership in the same statement that resets the state, so the
	// orchestrator of the cancelled attempt is already superseded.
	stale := domain.WithOrchestratorEpoch(ctx, owner)
	_, err = repo.UpdateFlowState(stale, runID, domain.FlowStateCompleted, 5, "stale")
	assert.Error(t, err, "the cancelled attempt's orchestrator must not conclude the resumed flow")

	next, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	assert.Greater(t, next, owner, "the resumed flow's owner must hold a newer token")
	_, err = repo.UpdateFlowState(domain.WithOrchestratorEpoch(ctx, next), runID,
		domain.FlowStateRunning, 5, "")
	require.NoError(t, err)
}

// The anchor's `<> 'succeeded'` guard is what lets a resume wake a cancelled
// anchor, so it cannot be tightened to "not terminal" without breaking resume.
// The epoch is what stops a superseded orchestrator doing the same resurrection.
func TestSetAnchorRunningRefusesASupersededOwner(t *testing.T) {
	ctx := context.Background()
	repo, runID := epochFixture(t)
	owner, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)

	cancelAnchor := func() {
		t.Helper()
		_, err := repo.DB.ExecContext(ctx, `UPDATE agent_runs SET status='cancelled' WHERE id=?`, runID)
		require.NoError(t, err)
	}
	anchorStatus := func() string {
		t.Helper()
		var status string
		require.NoError(t, repo.DB.QueryRowContext(ctx,
			`SELECT status FROM agent_runs WHERE id=?`, runID).Scan(&status))
		return status
	}

	cancelAnchor()
	require.NoError(t, repo.SetAnchorRunning(domain.WithOrchestratorEpoch(ctx, owner), runID),
		"the live owner may wake a cancelled anchor — that is what resume needs")
	assert.Equal(t, "running", anchorStatus())

	cancelAnchor()
	newer, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	// A superseded write is a no-op, not an error: the caller turns an error into
	// a flow_failed event, which a stale goroutine must not be able to emit.
	require.NoError(t, repo.SetAnchorRunning(domain.WithOrchestratorEpoch(ctx, owner), runID))
	assert.Equal(t, "cancelled", anchorStatus(),
		"a superseded orchestrator must not resurrect the anchor")

	require.NoError(t, repo.SetAnchorRunning(domain.WithOrchestratorEpoch(ctx, newer), runID))
	assert.Equal(t, "running", anchorStatus())
}

// RETURNING makes the increment and the read one statement, so the total handed
// back is the one THIS call produced. A zero-token call is a read: it must report
// the accumulated spend without changing it, which is what the recovery path uses
// to settle an attempt against the ledger the fold loop already accumulated.
func TestAddTokenUsageReturnsItsOwnIncrement(t *testing.T) {
	ctx := context.Background()
	repo, runID := epochFixture(t)

	total, err := repo.AddTokenUsage(ctx, runID, 100)
	require.NoError(t, err)
	assert.Equal(t, int64(100), total)
	total, err = repo.AddTokenUsage(ctx, runID, 250)
	require.NoError(t, err)
	assert.Equal(t, int64(350), total)

	total, err = repo.AddTokenUsage(ctx, runID, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(350), total, "a zero increment reads the ledger back")
	run, err := repo.GetRun(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, int64(350), run.TotalTokensUsed, "the read must not have changed it")

	// A superseded owner's increment is refused and bills nothing.
	owner, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	newer, err := repo.AcquireOrchestratorEpoch(ctx, runID)
	require.NoError(t, err)
	_, err = repo.AddTokenUsage(domain.WithOrchestratorEpoch(ctx, owner), runID, 999)
	assert.Error(t, err)
	total, err = repo.AddTokenUsage(domain.WithOrchestratorEpoch(ctx, newer), runID, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(350), total, "the refused increment must not have billed")
}
