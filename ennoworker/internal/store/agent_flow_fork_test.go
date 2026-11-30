package store_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// forkReadFixture creates one terminal flow run and returns its repo, id, and the
// frozen definition/digest it was created with.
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