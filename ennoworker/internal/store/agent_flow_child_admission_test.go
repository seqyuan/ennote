package store_test

// The admission-refusal contract of agentflow.ChildProvider, exercised against
// the real delegation substrate: a refusal must be matchable as BOTH the
// orchestrator's sentinel and the store's own, and must report the observed
// counts. A single-%w regression here would silently degrade the orchestrator's
// classification to a generic creation failure.

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateTaskChildAdmissionRefusalIsClassifiable(t *testing.T) {
	db, flowRuns, projectID, _, heroVersionID := setupFlowFixture(t)
	ctx := context.Background()
	def, err := agentflow.ParseDefinition([]byte(flowYAML("child-admission", "")))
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

	// One invocation per parent Run: the second dispatch of the same Hero is a
	// deterministic refusal, which is the case a bare error would misreport.
	var heroDef domain.HeroDefinition
	require.NoError(t, json.Unmarshal(producerNode.HeroDefinitionJSON, &heroDef))
	heroDef.DelegationPolicy.MaxInvocationsPerParentRun = 1
	heroDefJSON, err := json.Marshal(heroDef)
	require.NoError(t, err)

	policies := &fileconfig.PolicyStore{Path: filepath.Join(t.TempDir(), "config", "policies.json")}
	children := &store.OrchestratorChildren{
		DB: db, Delegations: &store.DelegationRepo{DB: db, Policies: policies}, Policies: policies,
	}
	spec := agentflow.ChildSpec{
		Handle: "producer", HeroVersionID: heroVersionID, Assignment: "a",
		HeroDefinitionJSON: heroDefJSON, Budget: ceiling,
	}
	first, err := children.CreateTaskChild(ctx, run.RunID, session.ID, spec)
	require.NoError(t, err)
	require.NotEmpty(t, first.RunID)

	_, err = children.CreateTaskChild(ctx, run.RunID, session.ID, spec)
	require.Error(t, err)
	assert.True(t, errors.Is(err, agentflow.ErrChildAdmissionRejected),
		"the orchestrator classifies the refusal as an admission rejection")
	assert.True(t, errors.Is(err, store.ErrDelegationNotAuthorized),
		"existing callers keep matching the store sentinel")
	assert.Contains(t, err.Error(), "2 of 1",
		"the refusal reports the observed usage, including prior dispatches")
}
