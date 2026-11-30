package graphrun_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// publishTypedInputGraph writes and publishes a one-task graph with the given
// input ports and no fan_out, so the only freeze gate under test is the input
// type check.
func (f *overFreezeFixture) publishTypedInputGraph(t *testing.T, graphID string, inputs map[string]domain.FlowPort) {
	t.Helper()
	document := admissionHeroDocument(f.modelID)
	document.Handle = graphID + "-hero"
	_, _, err := f.sources.CreateHero(document)
	require.NoError(t, err)
	heroRevision, err := f.sources.PublishHeroRevision(document.Handle)
	require.NoError(t, err)
	_, _, err = f.sources.CreateGraphDefinition(graphID, "Pipeline "+graphID)
	require.NoError(t, err)
	definition := &domain.FlowDefinition{
		SchemaVersion: domain.FlowSchemaVersion, ID: graphID, Name: "Pipeline " + graphID,
		Budget: domain.FlowBudget{MaxTotalTokens: 100000},
		Inputs: inputs,
		Tasks: map[string]domain.FlowTask{"work": {
			Type: domain.FlowTaskHero, Hero: "global/" + document.Handle + "@" + heroRevision.ID(),
			Goal: "Do the work",
		}},
	}
	definitionYAML, err := agentflow.DefinitionToYAML(definition)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(f.sources.GraphsDir(), graphID, "graph.yaml"), definitionYAML, 0o600))
	revision, err := f.sources.PublishGraphRevision(graphID)
	require.NoError(t, err)
	_, err = f.service.Projects.UpdateGraphBindings(context.Background(), f.project.ID,
		func(bindings *[]projectstore.GraphBinding) error {
			*bindings = append(*bindings, projectstore.GraphBinding{
				SourceKind: projectstore.SourceKindGraph, GraphID: graphID, Revision: revision.ID(), Enabled: true,
			})
			return nil
		})
	require.NoError(t, err)
}

func (f *overFreezeFixture) startWithInputs(t *testing.T, graphID string, inputs map[string]any) error {
	t.Helper()
	ctx := context.Background()
	_, err := f.service.Start(ctx, f.project.ID, graphID, 0, f.session.ID, inputs, nil)
	db, openErr := f.sessions.OpenSession(ctx, f.session.ID)
	require.NoError(t, openErr)
	runs, listErr := (&store.AgentFlowRunRepo{DB: db}).ListSessionRuns(ctx, f.session.ID, 10)
	require.NoError(t, listErr)
	if err != nil {
		assert.Empty(t, runs, "a freeze refusal must not leave a Run row")
	}
	return err
}

// A wrongly typed input fails the Run start with the named code and leaves no
// Run row: the gate fires at freeze, before anything is dispatched.
func TestFreezeInputTypeMismatch(t *testing.T) {
	f := newOverFreezeFixture(t)
	f.publishTypedInputGraph(t, "typed", map[string]domain.FlowPort{
		"topic": {Type: domain.PortTypeString},
		"count": {Type: domain.PortTypeInt},
	})

	err := f.startWithInputs(t, "typed", map[string]any{"topic": float64(3), "count": float64(1)})
	require.Error(t, err)
	assert.Equal(t, domain.ErrorInputTypeMismatch, domain.ErrorCodeOf(err))
	assert.Contains(t, err.Error(), `input "topic"`)

	err = f.startWithInputs(t, "typed", map[string]any{"topic": "x", "count": "1"})
	require.Error(t, err)
	assert.Equal(t, domain.ErrorInputTypeMismatch, domain.ErrorCodeOf(err))
}

// Matching inputs start the Run exactly as before the gate existed.
func TestFreezeInputTypesAcceptMatchingValues(t *testing.T) {
	f := newOverFreezeFixture(t)
	f.publishTypedInputGraph(t, "typed-ok", map[string]domain.FlowPort{
		"topic": {Type: domain.PortTypeString},
		"count": {Type: domain.PortTypeInt},
	})
	require.NoError(t, f.startWithInputs(t, "typed-ok", map[string]any{"topic": "x", "count": float64(3)}))
}
