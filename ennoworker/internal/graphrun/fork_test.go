package graphrun

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTransitiveAncestors(t *testing.T) {
	def := &domain.FlowDefinition{Tasks: map[string]domain.FlowTask{
		"a": {},
		"b": {Depends: []string{"a"}},
		"c": {Depends: []string{"a", "b"}},
		"d": {Depends: []string{"c"}},
	}}
	assert.Equal(t, map[string]bool{"a": true, "b": true, "c": true}, transitiveAncestors(def, "d"))
	assert.Equal(t, map[string]bool{"a": true}, transitiveAncestors(def, "b"))
	assert.Empty(t, transitiveAncestors(def, "a"), "a root has no ancestors")
}

// forkServiceFixture starts one pending two-task run (produce -> review) and
// returns the service plus the ids needed to fork it.
func forkServiceFixture(t *testing.T) (*Service, string, string, string) {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	models := fileconfig.NewModelStore(
		filepath.Join(home, "config", "models.json"),
		filepath.Join(home, "config", "provider-auth.json"),
		filepath.Join(home, "config", "settings.json"),
	)
	_, err := models.CreateProvider(ctx, fileconfig.CreateProviderInput{
		Key: "provider", Name: "Provider", ProviderType: domain.ProviderOpenAICompatible,
		BaseURL: "https://provider.test/v1", APIKey: "sk-graph-secret",
	})
	require.NoError(t, err)
	model, err := models.CreateModel(ctx, fileconfig.CreateModelInput{
		ProviderID: "provider", ModelName: "graph-model", ContextWindow: 32768, MaxOutputTokens: 4096,
		SupportsToolUse: true, ThinkingDialect: domain.ThinkingDialectNone,
		SupportedThinkingEfforts: []domain.ThinkingEffort{domain.ThinkingDefault}, IsDefault: true,
	})
	require.NoError(t, err)
	sources := &globalsource.Store{HomeDir: home}
	hero := func(handle, prompt string) *heroesource.Document {
		return &heroesource.Document{
			SchemaVersion: 1, Handle: handle, Name: handle, Description: "task worker",
			Model:  heroesource.ModelBinding{Ref: model.ID, ThinkingEffort: domain.ThinkingDefault, Fallbacks: []string{}},
			Skills: []heroesource.SkillBinding{}, Authority: heroesource.AuthorityReadOnly,
			PermissionCeiling: domain.PermissionDiscuss, AllowedTools: []string{"read"},
			Context: heroesource.ContextPolicy{DefaultMode: domain.HeroContextTask,
				AllowedModes: []domain.HeroContextMode{domain.HeroContextTask}, OwnExecutionContinuity: domain.HeroContinuityNone},
			Delegation: heroesource.DelegationPolicy{Admission: domain.DelegationAutoWithinBudget,
				AllowedCallerKinds: []string{"host"}, AllowedStrategies: []string{"single"},
				MaxInvocationsPerParentRun: 2, MaxConcurrentInstances: 1,
				BudgetCeiling: heroesource.DelegationBudgetCeiling{MaxModelCalls: 4, MaxToolCalls: 8,
					MaxTotalTokens: 20000, MaxOutputTokens: 4000, MaxCostUSDMicros: 100000, MaxWallTimeMS: 120000}},
			OutputContract: "text-v1", MaxLoopIterations: 8, Prompt: prompt,
		}
	}
	_, _, err = sources.CreateHero(hero("reviewer", "Review."))
	require.NoError(t, err)
	_, err = sources.PublishHeroRevision("reviewer")
	require.NoError(t, err)
	_, _, err = sources.CreateGraphDefinition("pipeline", "Pipeline")
	require.NoError(t, err)
	_, err = sources.CreateGraphHero("pipeline", hero("producer", "Produce."))
	require.NoError(t, err)
	definition := &domain.FlowDefinition{
		SchemaVersion: domain.FlowSchemaVersion, ID: "pipeline", Name: "Pipeline",
		Inputs: map[string]domain.FlowPort{"target": {Type: domain.PortTypeString, Required: true}},
		Budget: domain.FlowBudget{MaxTotalTokens: 40000},
		Tasks: map[string]domain.FlowTask{
			"produce": {Type: domain.FlowTaskHero, Hero: "local/producer", Goal: "Produce for {inputs.target}", Budget: &domain.FlowTaskBudget{Tokens: 1000}},
			"review":  {Type: domain.FlowTaskHero, Hero: "global/reviewer", Goal: "Review", Depends: []string{"produce"}},
		},
	}
	encoded, err := agentflow.DefinitionToYAML(definition)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(sources.GraphsDir(), "pipeline", "graph.yaml"), encoded, 0o600))
	graphRevision, err := sources.PublishGraphRevision("pipeline")
	require.NoError(t, err)
	projects := &projectstore.Store{Root: filepath.Join(home, "projects")}
	project, _, err := projects.CreateWithWorkspace(ctx, domain.CreateProjectInput{Name: "Project", HostPath: t.TempDir()})
	require.NoError(t, err)
	sessions := sessionstore.NewManager(projects.Root, projects)
	t.Cleanup(func() { require.NoError(t, sessions.Close()) })
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: project.ID, Title: "Session"})
	require.NoError(t, err)
	_, err = projects.UpdateGraphBindings(ctx, project.ID, func(bindings *[]projectstore.GraphBinding) error {
		*bindings = append(*bindings, projectstore.GraphBinding{SourceKind: projectstore.SourceKindGraph, GraphID: "pipeline", Revision: graphRevision.ID(), Enabled: true})
		return nil
	})
	require.NoError(t, err)
	service := &Service{Sources: sources, Models: &store.ModelRepo{Files: models}, Sessions: sessions, Projects: projects}
	run, err := service.Start(ctx, project.ID, "pipeline", 0, session.ID, map[string]any{"target": "src/main.go"}, nil)
	require.NoError(t, err)
	return service, project.ID, session.ID, run.RunID
}

// terminateSource marks the source run completed and its produce node folded, so
// it is a stable checkpoint a fork can copy.
func terminateSource(t *testing.T, service *Service, sessionID, runID string) {
	t.Helper()
	ctx := context.Background()
	db, err := service.Sessions.OpenSession(ctx, sessionID)
	require.NoError(t, err)
	repo := &store.AgentFlowRunRepo{DB: db}
	nodes, err := repo.ListNodes(ctx, runID)
	require.NoError(t, err)
	output := json.RawMessage(`{"changedFiles":["a.go"]}`)
	for _, n := range nodes {
		if n.Handle == "produce" {
			_, err := repo.UpdateNode(ctx, runID, store.NodeUpdate{
				TaskIndex: n.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
				SetState: domain.FlowNodeCompleted, OutputRef: output,
			})
			require.NoError(t, err)
		}
	}
	_, err = repo.UpdateFlowState(ctx, runID, domain.FlowStateCompleted, 1000, "")
	require.NoError(t, err)
	require.NoError(t, repo.TerminateAnchor(ctx, runID, domain.RunSucceeded, "", ""))
}

// A fork from review copies the completed produce ancestor and replays review,
// landing in the same Session with lineage recorded and zero inherited usage.
func TestServiceForkCopiesAncestorAndReplays(t *testing.T) {
	service, projectID, sessionID, runID := forkServiceFixture(t)
	terminateSource(t, service, sessionID, runID)
	ctx := context.Background()
	forked, err := service.Fork(ctx, projectID, sessionID, runID, "review", "", "")
	require.NoError(t, err)
	assert.Equal(t, sessionID, forked.SessionID)
	assert.Equal(t, runID, forked.ForkedFromRunID)
	assert.Equal(t, "review", forked.ForkedFromTask)
	assert.True(t, forked.ForkReplayed)
	assert.Equal(t, int64(0), forked.TotalTokensUsed)

	db, err := service.Sessions.OpenSession(ctx, sessionID)
	require.NoError(t, err)
	nodes, err := (&store.AgentFlowRunRepo{DB: db}).ListNodes(ctx, forked.RunID)
	require.NoError(t, err)
	byHandle := map[string]*domain.RunAgentFlowNode{}
	for _, n := range nodes {
		byHandle[n.Handle] = n
	}
	assert.Equal(t, domain.FlowNodeCompleted, byHandle["produce"].TerminalState)
	assert.Empty(t, byHandle["produce"].ChildRunID)
	assert.Equal(t, domain.FlowNodePending, byHandle["review"].TerminalState)
}

// A fork refuses a non-terminal source, an unknown task, and preserves the source.
func TestServiceForkGuards(t *testing.T) {
	service, projectID, sessionID, runID := forkServiceFixture(t)
	ctx := context.Background()

	// Source still pending: not a terminal verdict.
	_, err := service.Fork(ctx, projectID, sessionID, runID, "review", "", "")
	require.Error(t, err)
	assert.Equal(t, domain.ErrorForkRunNotTerminal, domain.ErrorCodeOf(err))

	terminateSource(t, service, sessionID, runID)
	// Unknown task in the frozen revision.
	_, err = service.Fork(ctx, projectID, sessionID, runID, "nope", "", "")
	require.Error(t, err)
	assert.Equal(t, domain.ErrorForkTaskUnknown, domain.ErrorCodeOf(err))
}

// An idempotent retry returns the original fork and does NOT fire the starter
// again: the run was already handed to the orchestrator on the first request.
func TestServiceForkIdempotentRetrySkipsStarter(t *testing.T) {
	service, projectID, sessionID, runID := forkServiceFixture(t)
	terminateSource(t, service, sessionID, runID)
	ctx := context.Background()
	var started []string
	service.OnRunStarted = func(_ context.Context, _ *sql.DB, _ string, newRunID string) error {
		started = append(started, newRunID)
		return nil
	}
	first, err := service.Fork(ctx, projectID, sessionID, runID, "review", "", "retry-key")
	require.NoError(t, err)
	again, err := service.Fork(ctx, projectID, sessionID, runID, "review", "", "retry-key")
	require.NoError(t, err)
	assert.Equal(t, first.RunID, again.RunID)
	assert.Equal(t, []string{first.RunID}, started)
}
