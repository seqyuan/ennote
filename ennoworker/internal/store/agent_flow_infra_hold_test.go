package store_test

// B3. Durable infrastructure-hold state of a task node, and the child failure
// code the orchestrator reads to classify it. The hold columns are generic (any
// node row carries them), so these pin the CAS read/write round-trip and the
// agent_runs.error_code read against a real Session database, independently of
// the hold runtime.

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFlowNodeInfraHoldRoundTrip(t *testing.T) {
	flowRuns, runID := schedulingRunFixture(t)
	ctx := context.Background()
	producer := nodeByHandle(t, flowRuns, runID, "producer")
	assert.Nil(t, producer.ResumeAt, "a fresh node is not held")
	assert.Empty(t, producer.HoldReason)
	assert.Equal(t, 0, producer.HoldCount)
	assert.Nil(t, producer.HoldStartedAt)

	resume := time.Date(2026, 11, 30, 0, 0, 5, 0, time.UTC)
	started := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	count := 1
	_, err := flowRuns.UpdateNode(ctx, runID, store.NodeUpdate{
		TaskIndex: producer.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodePending, ResumeAt: &resume, HoldReason: "rate_limited",
		HoldCount: &count, HoldStartedAt: &started,
	})
	require.NoError(t, err)

	read := nodeByHandle(t, flowRuns, runID, "producer")
	require.NotNil(t, read.ResumeAt)
	assert.True(t, read.ResumeAt.Equal(resume))
	assert.Equal(t, "rate_limited", read.HoldReason)
	assert.Equal(t, 1, read.HoldCount)
	require.NotNil(t, read.HoldStartedAt)
	assert.True(t, read.HoldStartedAt.Equal(started))

	// A plain state write (nil hold fields) leaves the hold state alone: only the
	// explicit tri-state writes touch the columns.
	_, err = flowRuns.UpdateNode(ctx, runID, store.NodeUpdate{
		TaskIndex: producer.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeRunning,
	})
	require.NoError(t, err)
	read = nodeByHandle(t, flowRuns, runID, "producer")
	require.NotNil(t, read.ResumeAt)
	assert.Equal(t, 1, read.HoldCount)
	assert.Equal(t, "rate_limited", read.HoldReason)

	// A non-nil zero time clears the nullable timestamps back to NULL (the node
	// is dispatchable again); the counter and reason are left for the record.
	zero := time.Time{}
	_, err = flowRuns.UpdateNode(ctx, runID, store.NodeUpdate{
		TaskIndex: producer.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeRunning},
		SetState: domain.FlowNodeRunning, ResumeAt: &zero, HoldStartedAt: &zero,
	})
	require.NoError(t, err)
	read = nodeByHandle(t, flowRuns, runID, "producer")
	assert.Nil(t, read.ResumeAt)
	assert.Nil(t, read.HoldStartedAt)
	assert.Equal(t, 1, read.HoldCount)
}

func TestChildFailureCodeReadsAgentRunErrorCode(t *testing.T) {
	db, flowRuns, projectID, _, heroVersionID := setupFlowFixture(t)
	ctx := context.Background()
	def, err := agentflow.ParseDefinition([]byte(flowYAML("failure-code", "")))
	require.NoError(t, err)
	version := flowVersionFromDef(def)
	inputs, err := store.NormalizeFlowInputs(def, map[string]any{"target": "src/main.go"}, nil)
	require.NoError(t, err)
	freeze, diagnostics, err := freezeFlowForTest(t, db, flowRuns, projectID, "", def, inputs)
	require.NoError(t, err, diagnostics)
	session := sqlCreateSession(t, db, projectID)
	run, err := flowRuns.CreateFlowRun(ctx, store.CreateFlowRunInput{
		SessionID: session.ID, ProjectID: projectID, FlowVersionID: version.ID,
		DefinitionJSON: version.DefinitionJSON, ConfigDigest: version.ConfigDigest, InputsJSON: inputs,
	}, freeze)
	require.NoError(t, err)
	var producerNode *store.FlowNodeFreeze
	for i := range freeze {
		if freeze[i].Handle == "producer" {
			producerNode = &freeze[i]
		}
	}
	require.NotNil(t, producerNode)
	var ceiling domain.BudgetCeilingJSON
	require.NoError(t, json.Unmarshal(producerNode.BudgetJSON, &ceiling))
	policies := &fileconfig.PolicyStore{Path: filepath.Join(t.TempDir(), "config", "policies.json")}
	children := &store.OrchestratorChildren{
		DB: db, Delegations: &store.DelegationRepo{DB: db, Policies: policies}, Policies: policies,
	}
	info, err := children.CreateTaskChild(ctx, run.RunID, session.ID, agentflow.ChildSpec{
		Handle: "producer", HeroVersionID: heroVersionID, Assignment: "a",
		HeroDefinitionJSON: producerNode.HeroDefinitionJSON, Budget: ceiling,
	})
	require.NoError(t, err)

	// A child with no failure code reads as "" (the ordinary retry/fail path).
	code, err := children.ChildFailureCode(ctx, info.RunID)
	require.NoError(t, err)
	assert.Empty(t, code)

	// The durable code the child finalizer writes is what the orchestrator reads.
	_, err = db.ExecContext(ctx, `UPDATE agent_runs SET status='failed', error_code=? WHERE id=?`,
		string(domain.ErrorProviderRateLimited), info.RunID)
	require.NoError(t, err)
	code, err = children.ChildFailureCode(ctx, info.RunID)
	require.NoError(t, err)
	assert.Equal(t, string(domain.ErrorProviderRateLimited), code)

	// An absent row is not an error: the caller only asks after a terminal status.
	code, err = children.ChildFailureCode(ctx, "no-such-child")
	require.NoError(t, err)
	assert.Empty(t, code)
}
