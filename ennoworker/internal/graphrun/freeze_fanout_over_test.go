package graphrun_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/graphrun"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type overFreezeFixture struct {
	service  *graphrun.Service
	sources  *globalsource.Store
	sessions *sessionstore.Manager
	project  domain.Project
	session  domain.Session
	modelID  string
}

func newOverFreezeFixture(t *testing.T) *overFreezeFixture {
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
	projects := &projectstore.Store{Root: filepath.Join(home, "projects")}
	project, _, err := projects.CreateWithWorkspace(ctx, domain.CreateProjectInput{Name: "Project", HostPath: t.TempDir()})
	require.NoError(t, err)
	sessions := sessionstore.NewManager(projects.Root, projects)
	t.Cleanup(func() { require.NoError(t, sessions.Close()) })
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: project.ID, Title: "Session"})
	require.NoError(t, err)
	return &overFreezeFixture{
		service: &graphrun.Service{
			Sources: &globalsource.Store{HomeDir: home}, Models: &store.ModelRepo{Files: models},
			Sessions: sessions, Projects: projects,
		},
		sources: &globalsource.Store{HomeDir: home}, sessions: sessions,
		project: *project, session: *session, modelID: model.ID,
	}
}

// publishOverGraph writes and publishes a one-task graph whose fan_out expands
// the frozen `samples` list. The Hero document is the caller's, so a case can
// set delegation limits the freeze gate has to enforce.
func (f *overFreezeFixture) publishOverGraph(t *testing.T, graphID string, fanOut domain.FlowFanOut,
	heroDocument *heroesource.Document) {
	t.Helper()
	heroDocument.Handle = graphID + "-hero"
	_, _, err := f.sources.CreateHero(heroDocument)
	require.NoError(t, err)
	heroRevision, err := f.sources.PublishHeroRevision(heroDocument.Handle)
	require.NoError(t, err)
	_, _, err = f.sources.CreateGraphDefinition(graphID, "Pipeline "+graphID)
	require.NoError(t, err)
	definition := &domain.FlowDefinition{
		SchemaVersion: domain.FlowSchemaVersion, ID: graphID, Name: "Pipeline " + graphID,
		Budget: domain.FlowBudget{MaxTotalTokens: 100000},
		Inputs: map[string]domain.FlowPort{"samples": {Type: domain.PortTypeList, Items: domain.PortTypeString}},
		Tasks: map[string]domain.FlowTask{"scan": {
			Type: domain.FlowTaskHero, Hero: "global/" + heroDocument.Handle + "@" + heroRevision.ID(),
			Goal: "Scan the sample", FanOut: &fanOut,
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

// startWithSamples starts the graph and reports the error, plus whether any Run
// row exists. A freeze refusal must leave no Run behind: the whole point of
// gating at freeze is that nothing was dispatched.
func (f *overFreezeFixture) startWithSamples(t *testing.T, graphID string, samples []any) error {
	t.Helper()
	ctx := context.Background()
	_, err := f.service.Start(ctx, f.project.ID, graphID, 0, f.session.ID, map[string]any{"samples": samples}, nil)
	db, openErr := f.sessions.OpenSession(ctx, f.session.ID)
	require.NoError(t, openErr)
	runs, listErr := (&store.AgentFlowRunRepo{DB: db}).ListSessionRuns(ctx, f.session.ID, 10)
	require.NoError(t, listErr)
	if err != nil {
		assert.Empty(t, runs, "a freeze refusal must not leave a Run row")
	}
	return err
}

func sampleList(length int) []any {
	values := make([]any, length)
	for i := range values {
		values[i] = "sample"
	}
	return values
}

// The count is the frozen list length. A length outside min..max fails at Run
// start, before any child exists - it is neither truncated down to max nor
// padded up to min.
func TestFreezeFanOutCountBounds(t *testing.T) {
	f := newOverFreezeFixture(t)
	f.publishOverGraph(t, "bounds", domain.FlowFanOut{Min: 1, Max: 3, Over: "samples"},
		admissionHeroDocument(f.modelID))

	err := f.startWithSamples(t, "bounds", sampleList(4))
	require.Error(t, err)
	assert.Equal(t, domain.ErrorFanOutCountOutOfRange, domain.ErrorCodeOf(err))

	err = f.startWithSamples(t, "bounds", sampleList(0))
	require.Error(t, err)
	assert.Equal(t, domain.ErrorFanOutCountOutOfRange, domain.ErrorCodeOf(err))
}

// min: 0 makes an empty list a legitimate result rather than a failure.
func TestFreezeFanOutEmptyListWithMinZero(t *testing.T) {
	f := newOverFreezeFixture(t)
	f.publishOverGraph(t, "empty", domain.FlowFanOut{Min: 0, Max: 3, Over: "samples"},
		admissionHeroDocument(f.modelID))
	require.NoError(t, f.startWithSamples(t, "empty", sampleList(0)))
}

// The freeze gate is the authority: it checks the count the frozen inputs
// actually resolve to, not the declaration publish saw. Both limits are checked
// before a child exists, and the diagnostic names the frozen count rather than
// fan_out.min, which the author may have written as 0.
func TestFreezeFanOutAdmissionUsesFrozenCount(t *testing.T) {
	cases := []struct {
		name   string
		limit  func(*heroesource.Document)
		code   string
		length int
	}{
		{
			name: "invocations", code: "hero_invocation_limit_exceeded", length: 3,
			limit: func(d *heroesource.Document) {
				d.Delegation.MaxInvocationsPerParentRun = 2
				d.Delegation.MaxConcurrentInstances = 8
			},
		},
		{
			name: "concurrency", code: "hero_concurrency_limit_exceeded", length: 3,
			limit: func(d *heroesource.Document) {
				d.Delegation.MaxInvocationsPerParentRun = 8
				d.Delegation.MaxConcurrentInstances = 2
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOverFreezeFixture(t)
			document := admissionHeroDocument(f.modelID)
			tc.limit(document)
			f.publishOverGraph(t, tc.name, domain.FlowFanOut{Min: 0, Max: 8, Over: "samples"}, document)

			err := f.startWithSamples(t, tc.name, sampleList(tc.length))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.code)
			assert.Contains(t, err.Error(), "frozen fan_out instance count")
			assert.NotContains(t, err.Error(), "fan_out.min")
		})
	}
}
