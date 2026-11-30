package store_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func forkReadFixture(t *testing.T) (*store.AgentFlowRunRepo, string, json.RawMessage, string) {
	t.Helper()
	db, flowRuns, projectID, _, _ := setupFlowFixture(t)
	ctx := context.Background()
	session := sqlCreateSession(t, db, projectID)
	def, err := agentflow.ParseDefinition([]byte(flowYAML("fork-read", "")))
	require.NoError(t, err)
	version := flowVersionFromDef(def)
	inputs, err := store.NormalizeFlowInputs(def, map[string]any{"target": "src/main.go"}, nil)
	require.NoError(t, err)
	freeze, diagnostics, err := freezeFlowForTest(t, db, flowRuns, projectID, "", def, inputs)
	require.NoError(t, err, diagnostics)
	run, err := flowRuns.CreateFlowRun(ctx, store.CreateFlowRunInput{
		SessionID: session.ID, ProjectID: projectID, FlowVersionID: version.ID,
		DefinitionJSON: version.DefinitionJSON, ConfigDigest: version.ConfigDigest, InputsJSON: inputs,
	}, freeze)
	require.NoError(t, err)
	require.NoError(t, flowRuns.TerminateAnchor(ctx, run.RunID, domain.RunSucceeded, "", ""))
	return flowRuns, run.RunID, version.DefinitionJSON, version.ConfigDigest
}

// A run that was not forked reads empty lineage and forkReplayed=false, so it is
// indistinguishable from a run that predates the feature.
func TestGetRunNonForkedHasNoLineage(t *testing.T) {
	flowRuns, runID, _, _ := forkReadFixture(t)
	run, err := flowRuns.GetRun(context.Background(), runID)
	require.NoError(t, err)
	assert.Empty(t, run.ForkedFromRunID)
	assert.Empty(t, run.ForkedFromTask)
	assert.False(t, run.ForkReplayed)
}

// Lineage written by the fork path round-trips through GetRun and the list reads,
// and forkReplayed is derived (true exactly when a source run is recorded).
func TestGetRunReadsForkLineage(t *testing.T) {
	flowRuns, runID, _, _ := forkReadFixture(t)
	ctx := context.Background()
	_, err := flowRuns.DB.ExecContext(ctx,
		`UPDATE run_agent_flow SET forked_from_run_id=?, forked_from_task=? WHERE run_id=?`,
		"run-source", "reviewer", runID)
	require.NoError(t, err)

	run, err := flowRuns.GetRun(ctx, runID)
	require.NoError(t, err)
	assert.Equal(t, "run-source", run.ForkedFromRunID)
	assert.Equal(t, "reviewer", run.ForkedFromTask)
	assert.True(t, run.ForkReplayed)

	runs, err := flowRuns.ListSessionRuns(ctx, run.SessionID, 50)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, "run-source", runs[0].ForkedFromRunID)
	assert.True(t, runs[0].ForkReplayed)
}

// GetRunSnapshot exposes the frozen definition and digest a fork reuses verbatim.
func TestGetRunSnapshotReturnsFrozenPlan(t *testing.T) {
	flowRuns, runID, definition, digest := forkReadFixture(t)
	snap, err := flowRuns.GetRunSnapshot(context.Background(), runID)
	require.NoError(t, err)
	assert.Equal(t, runID, snap.Run.RunID)
	assert.JSONEq(t, string(definition), string(snap.DefinitionJSON))
	assert.Equal(t, digest, snap.ConfigDigest)
}

// A row whose frozen revision is missing (legacy / unreadable) is a named error,
// never a silently empty plan a fork could seed from.
func TestGetRunSnapshotRejectsUnreadableRevision(t *testing.T) {
	flowRuns, runID, _, _ := forkReadFixture(t)
	ctx := context.Background()
	_, err := flowRuns.DB.ExecContext(ctx,
		`UPDATE run_agent_flow SET definition_json='', config_digest='' WHERE run_id=?`, runID)
	require.NoError(t, err)
	_, err = flowRuns.GetRunSnapshot(ctx, runID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no readable frozen revision")
}

// completeNode marks a source node completed with an output, a verdict, and a
// child id, mirroring a folded checkpoint a fork may copy.
func completeNode(t *testing.T, repo *store.AgentFlowRunRepo, runID, handle string) {
	t.Helper()
	nodes, err := repo.ListNodes(context.Background(), runID)
	require.NoError(t, err)
	var node *domain.RunAgentFlowNode
	for _, n := range nodes {
		if n.Handle == handle {
			node = n
		}
	}
	require.NotNil(t, node, "handle %s", handle)
	output := json.RawMessage(`{"changedFiles":["a.go"]}`)
	verdict := json.RawMessage(`{"result":"holds","checks":[{"check":"non-empty","verdict":"holds"}]}`)
	_, err = repo.UpdateNode(context.Background(), runID, store.NodeUpdate{
		TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeCompleted, ChildRunID: "child-" + handle,
		OutputRef: output, AcceptanceVerdict: &verdict,
	})
	require.NoError(t, err)
}

// forkInput builds the CreateFlowRunInput a fork reuses from a source snapshot.
func forkInput(t *testing.T, repo *store.AgentFlowRunRepo, runID string) store.CreateFlowRunInput {
	t.Helper()
	snap, err := repo.GetRunSnapshot(context.Background(), runID)
	require.NoError(t, err)
	return store.CreateFlowRunInput{
		SessionID: snap.Run.SessionID, ProjectID: snap.Run.ProjectID, FlowVersionID: snap.Run.FlowVersionID,
		DefinitionJSON: snap.DefinitionJSON, ConfigDigest: snap.ConfigDigest, InputsJSON: snap.Run.InputsJSON,
	}
}

// A fork copies the completed ancestors of the fork point as checkpoints (never
// re-run) and seeds the rest pending. The copied node keeps its output but loses
// the source's child ids; the new run starts at zero usage with lineage recorded.
func TestForkFlowRunCopiesAncestorsAndReplaysRest(t *testing.T) {
	flowRuns, sourceID, _, _ := forkReadFixture(t)
	ctx := context.Background()
	completeNode(t, flowRuns, sourceID, "producer")

	// Fork from reviewer: producer is its only ancestor.
	forked, _, err := flowRuns.ForkFlowRun(ctx, forkInput(t, flowRuns, sourceID), sourceID, "reviewer",
		map[string]bool{"producer": true}, "")
	require.NoError(t, err)
	assert.NotEqual(t, sourceID, forked.RunID)
	assert.Equal(t, sourceID, forked.ForkedFromRunID)
	assert.Equal(t, "reviewer", forked.ForkedFromTask)
	assert.True(t, forked.ForkReplayed)
	assert.Equal(t, domain.FlowStatePending, forked.State)
	assert.Equal(t, int64(0), forked.TotalTokensUsed)

	nodes, err := flowRuns.ListNodes(ctx, forked.RunID)
	require.NoError(t, err)
	byHandle := map[string]*domain.RunAgentFlowNode{}
	for _, n := range nodes {
		byHandle[n.Handle] = n
	}
	producer := byHandle["producer"]
	assert.Equal(t, domain.FlowNodeCompleted, producer.TerminalState, "the completed ancestor is copied")
	assert.JSONEq(t, `{"changedFiles":["a.go"]}`, string(producer.OutputRef))
	assert.Empty(t, producer.ChildRunID, "the source's child id is not copied")
	assert.Empty(t, producer.ChildRunIDs)
	assert.Equal(t, 0, producer.Attempts)
	assert.Contains(t, string(producer.AcceptanceVerdict), `"inherited":true`)
	assert.Equal(t, domain.FlowNodePending, byHandle["reviewer"].TerminalState, "the fork point replays")
	assert.Equal(t, domain.FlowNodePending, byHandle["accept"].TerminalState)

	// The source run is untouched: its producer keeps its child id and verdict.
	sourceProducer := nodeByHandle(t, flowRuns, sourceID, "producer")
	assert.Equal(t, "child-producer", sourceProducer.ChildRunID)
	assert.NotContains(t, string(sourceProducer.AcceptanceVerdict), "inherited")
}

// An inherited verdict is the parent's judgment: the fork's run-level acceptance
// summary must not count it. The fork point (reviewer) declared no clause here, so
// the copied producer's inherited holds verdict leaves the fork with no summary.
func TestForkInheritedVerdictExcludedFromSummary(t *testing.T) {
	flowRuns, sourceID, _, _ := forkReadFixture(t)
	ctx := context.Background()
	completeNode(t, flowRuns, sourceID, "producer")
	// Give the source producer a declared clause so its verdict is summary-visible.
	producer := nodeByHandle(t, flowRuns, sourceID, "producer")
	_, err := flowRuns.DB.ExecContext(ctx,
		`UPDATE run_agent_flow_nodes SET acceptance_json=? WHERE run_id=? AND task_index=?`,
		`[{"file":"outputs/qc.csv","check":"non-empty"}]`, sourceID, producer.TaskIndex)
	require.NoError(t, err)

	forked, _, err := flowRuns.ForkFlowRun(ctx, forkInput(t, flowRuns, sourceID), sourceID, "reviewer",
		map[string]bool{"producer": true}, "")
	require.NoError(t, err)
	summary, err := flowRuns.AcceptanceSummary(ctx, forked.RunID)
	require.NoError(t, err)
	assert.Nil(t, summary, "an inherited verdict never folds into the fork's own summary")
}

// Two forks of one source produce two independent runs: no shared writes, each
// with its own id and zero usage (the body has no idempotency key). A Session
// allows one active top-level Run at a time, so the first fork's anchor is
// terminated before the second — the independence under test is that neither
// fork reads or mutates the other's state, not simultaneous anchors.
func TestForkConcurrentRunsAreIndependent(t *testing.T) {
	flowRuns, sourceID, _, _ := forkReadFixture(t)
	ctx := context.Background()
	completeNode(t, flowRuns, sourceID, "producer")
	input := forkInput(t, flowRuns, sourceID)
	first, _, err := flowRuns.ForkFlowRun(ctx, input, sourceID, "reviewer", map[string]bool{"producer": true}, "")
	require.NoError(t, err)
	require.NoError(t, flowRuns.TerminateAnchor(ctx, first.RunID, domain.RunSucceeded, "", ""))
	second, _, err := flowRuns.ForkFlowRun(ctx, input, sourceID, "reviewer", map[string]bool{"producer": true}, "")
	require.NoError(t, err)
	assert.NotEqual(t, first.RunID, second.RunID)
	assert.Equal(t, int64(0), first.TotalTokensUsed)
	assert.Equal(t, int64(0), second.TotalTokensUsed)
}

// A retry with the same Idempotency-Key returns the ORIGINAL fork (its current
// persisted state, not a fresh pending copy) and never creates a second row.
func TestForkIdempotencyKeyReplaysOriginal(t *testing.T) {
	flowRuns, sourceID, _, _ := forkReadFixture(t)
	ctx := context.Background()
	completeNode(t, flowRuns, sourceID, "producer")
	input := forkInput(t, flowRuns, sourceID)
	first, existing, err := flowRuns.ForkFlowRun(ctx, input, sourceID, "reviewer", map[string]bool{"producer": true}, "retry-key")
	require.NoError(t, err)
	assert.False(t, existing)

	// Advance the fork so the replay must read persisted state, not re-create.
	require.NoError(t, flowRuns.TerminateAnchor(ctx, first.RunID, domain.RunSucceeded, "", ""))
	_, err = flowRuns.UpdateFlowState(ctx, first.RunID, domain.FlowStateCompleted, 0, "")
	require.NoError(t, err)

	again, existing, err := flowRuns.ForkFlowRun(ctx, input, sourceID, "reviewer", map[string]bool{"producer": true}, "retry-key")
	require.NoError(t, err)
	assert.True(t, existing)
	assert.Equal(t, first.RunID, again.RunID)
	assert.Equal(t, domain.FlowStateCompleted, again.State)
	var count int
	require.NoError(t, flowRuns.DB.QueryRow(
		`SELECT COUNT(*) FROM run_agent_flow WHERE forked_from_run_id=?`, sourceID).Scan(&count))
	assert.Equal(t, 1, count)
}

// The key belongs to the original request: reusing it with a different fromTask
// is a conflict, not a second fork and not a silent replay of the old one.
func TestForkIdempotencyKeyConflictOnChangedTask(t *testing.T) {
	flowRuns, sourceID, _, _ := forkReadFixture(t)
	ctx := context.Background()
	completeNode(t, flowRuns, sourceID, "producer")
	input := forkInput(t, flowRuns, sourceID)
	_, _, err := flowRuns.ForkFlowRun(ctx, input, sourceID, "reviewer", map[string]bool{"producer": true}, "retry-key")
	require.NoError(t, err)
	_, _, err = flowRuns.ForkFlowRun(ctx, input, sourceID, "producer", map[string]bool{}, "retry-key")
	require.Error(t, err)
	assert.Equal(t, domain.ErrorForkIdempotencyConflict, domain.ErrorCodeOf(err))
}

// Two concurrent requests with the same key produce exactly one fork; both
// callers receive the same run id. The loser's anchor insert trips the session's
// one-active-top-run index; the recovery re-read resolves the winner's fork.
func TestForkIdempotencyKeyConcurrentRetry(t *testing.T) {
	flowRuns, sourceID, _, _ := forkReadFixture(t)
	ctx := context.Background()
	completeNode(t, flowRuns, sourceID, "producer")
	input := forkInput(t, flowRuns, sourceID)
	ids := make([]string, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			run, _, err := flowRuns.ForkFlowRun(ctx, input, sourceID, "reviewer", map[string]bool{"producer": true}, "same-key")
			errs[i] = err
			if run != nil {
				ids[i] = run.RunID
			}
		}(i)
	}
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.NotEmpty(t, ids[0])
	assert.Equal(t, ids[0], ids[1])
	var count int
	require.NoError(t, flowRuns.DB.QueryRow(
		`SELECT COUNT(*) FROM run_agent_flow WHERE forked_from_run_id=?`, sourceID).Scan(&count))
	assert.Equal(t, 1, count)
}

// The key is scoped to the source run: the same key on two different sources
// forks two independent runs.
func TestForkIdempotencyKeyScopedToSourceRun(t *testing.T) {
	ctx := context.Background()
	flowRunsA, sourceA, _, _ := forkReadFixture(t)
	flowRunsB, sourceB, _, _ := forkReadFixture(t)
	completeNode(t, flowRunsA, sourceA, "producer")
	completeNode(t, flowRunsB, sourceB, "producer")
	forkA, _, err := flowRunsA.ForkFlowRun(ctx, forkInput(t, flowRunsA, sourceA), sourceA, "reviewer", map[string]bool{"producer": true}, "shared-key")
	require.NoError(t, err)
	forkB, _, err := flowRunsB.ForkFlowRun(ctx, forkInput(t, flowRunsB, sourceB), sourceB, "reviewer", map[string]bool{"producer": true}, "shared-key")
	require.NoError(t, err)
	assert.NotEqual(t, forkA.RunID, forkB.RunID)
}
