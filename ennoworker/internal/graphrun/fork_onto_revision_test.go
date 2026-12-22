package graphrun

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// publishSecondRevision mutates the graph's definition on disk and publishes it,
// returning the new revision id. The source run keeps its own frozen revision.
func publishSecondRevision(t *testing.T, service *Service, mutate func(*domain.FlowDefinition)) string {
	t.Helper()
	path := filepath.Join(service.Sources.GraphsDir(), "pipeline", "graph.yaml")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	def, err := agentflow.ParseDefinition(raw)
	require.NoError(t, err)
	mutate(def)
	encoded, err := agentflow.DefinitionToYAML(def)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, encoded, 0o600))
	revision, err := service.Sources.PublishGraphRevision("pipeline")
	require.NoError(t, err)
	return revision.ID()
}

func forkedNodes(t *testing.T, service *Service, sessionID, runID string) map[string]*domain.RunAgentFlowNode {
	t.Helper()
	db, err := service.Sessions.OpenSession(context.Background(), sessionID)
	require.NoError(t, err)
	nodes, err := (&store.AgentFlowRunRepo{DB: db}).ListNodes(context.Background(), runID)
	require.NoError(t, err)
	byHandle := map[string]*domain.RunAgentFlowNode{}
	for _, node := range nodes {
		byHandle[node.Handle] = node
	}
	return byHandle
}

// Changing only the replayed task leaves the completed ancestor's identity intact,
// so its work is carried into the new revision instead of being paid for again.
func TestForkOntoRevisionCarriesAnUnchangedAncestor(t *testing.T) {
	service, projectID, sessionID, runID := forkServiceFixture(t)
	terminateSource(t, service, sessionID, runID)
	ctx := context.Background()
	revision := publishSecondRevision(t, service, func(def *domain.FlowDefinition) {
		task := def.Tasks["review"]
		task.Goal = "Review with a different emphasis"
		def.Tasks["review"] = task
	})

	forked, err := service.Fork(ctx, projectID, sessionID, runID, "review", revision, "")
	require.NoError(t, err)
	assert.Equal(t, FlowVersionID("pipeline", revision), forked.FlowVersionID,
		"the fork runs the target revision, not the source's")

	byHandle := forkedNodes(t, service, sessionID, forked.RunID)
	produce := byHandle["produce"]
	require.NotNil(t, produce)
	assert.Equal(t, domain.FlowNodeCompleted, produce.TerminalState,
		"an ancestor whose execution identity is unchanged keeps its checkpoint")
	assert.JSONEq(t, `{"changedFiles":["a.go"]}`, string(produce.OutputRef))
	assert.Empty(t, produce.ChildRunID, "the fork never inherits the source's children")
	assert.Equal(t, 0, produce.Attempts, "the fork never inherits a spent retry budget")
	assert.Equal(t, domain.FlowNodePending, byHandle["review"].TerminalState)
}

// Changing the ancestor's goal changes what it ran under, so its checkpoint cannot
// be carried: the new run would otherwise claim work produced against a different
// goal. This is the same rule that makes a model switch re-run the affected tasks.
func TestForkOntoRevisionRerunsAChangedAncestor(t *testing.T) {
	service, projectID, sessionID, runID := forkServiceFixture(t)
	terminateSource(t, service, sessionID, runID)
	ctx := context.Background()
	revision := publishSecondRevision(t, service, func(def *domain.FlowDefinition) {
		task := def.Tasks["produce"]
		task.Goal = "Produce something else for {inputs.target}"
		def.Tasks["produce"] = task
	})

	forked, err := service.Fork(ctx, projectID, sessionID, runID, "review", revision, "")
	require.NoError(t, err)
	produce := forkedNodes(t, service, sessionID, forked.RunID)["produce"]
	require.NotNil(t, produce)
	assert.Equal(t, domain.FlowNodePending, produce.TerminalState,
		"a changed goal is a changed execution identity, so the task re-runs")
	assert.Empty(t, produce.OutputRef, "no checkpoint may be carried across a changed identity")
}

// A new revision may add a task. Nodes are matched by handle and indexed by the
// TARGET, so the source's task count need not match.
func TestForkOntoRevisionWithAnAddedTask(t *testing.T) {
	service, projectID, sessionID, runID := forkServiceFixture(t)
	terminateSource(t, service, sessionID, runID)
	ctx := context.Background()
	revision := publishSecondRevision(t, service, func(def *domain.FlowDefinition) {
		def.Tasks["extra"] = domain.FlowTask{
			Type: domain.FlowTaskHero, Hero: "global/reviewer", Goal: "Extra", Depends: []string{"review"},
		}
	})

	forked, err := service.Fork(ctx, projectID, sessionID, runID, "review", revision, "")
	require.NoError(t, err)
	byHandle := forkedNodes(t, service, sessionID, forked.RunID)
	require.Len(t, byHandle, 3, "the target's task set wins, not the source's")
	assert.Equal(t, domain.FlowNodeCompleted, byHandle["produce"].TerminalState)
	require.NotNil(t, byHandle["extra"])
	assert.Equal(t, domain.FlowNodePending, byHandle["extra"].TerminalState)
}

// One idempotency key belongs to one request. Retrying it against a different
// target revision must be refused, not silently answered with the older fork.
func TestForkIdempotencyKeyIsBoundToItsTargetRevision(t *testing.T) {
	service, projectID, sessionID, runID := forkServiceFixture(t)
	terminateSource(t, service, sessionID, runID)
	ctx := context.Background()
	revision := publishSecondRevision(t, service, func(def *domain.FlowDefinition) {
		task := def.Tasks["review"]
		task.Goal = "Review differently"
		def.Tasks["review"] = task
	})

	first, err := service.Fork(ctx, projectID, sessionID, runID, "review", "", "one-key")
	require.NoError(t, err)
	_, err = service.Fork(ctx, projectID, sessionID, runID, "review", revision, "one-key")
	require.Error(t, err, "the same key against another revision is a different request")
	assert.Equal(t, domain.ErrorForkIdempotencyConflict, domain.ErrorCodeOf(err))

	// The same key against the same target still replays the original fork.
	again, err := service.Fork(ctx, projectID, sessionID, runID, "review", "", "one-key")
	require.NoError(t, err)
	assert.Equal(t, first.RunID, again.RunID)
}

// An unknown revision fails before any run row is written.
func TestForkOntoAnUnknownRevisionFails(t *testing.T) {
	service, projectID, sessionID, runID := forkServiceFixture(t)
	terminateSource(t, service, sessionID, runID)
	_, err := service.Fork(context.Background(), projectID, sessionID, runID, "review", "v999999", "")
	require.Error(t, err)
	assert.Equal(t, domain.ErrorForkRevisionUnreadable, domain.ErrorCodeOf(err))
}

// The preview must write nothing: it exists so the reader can decide before the
// spend starts, which a report delivered with a created run cannot do.
func TestForkPreviewCreatesNoRun(t *testing.T) {
	service, projectID, sessionID, runID := forkServiceFixture(t)
	terminateSource(t, service, sessionID, runID)
	ctx := context.Background()
	revision := publishSecondRevision(t, service, func(def *domain.FlowDefinition) {
		task := def.Tasks["produce"]
		task.Goal = "Produce something else for {inputs.target}"
		def.Tasks["produce"] = task
	})
	db, err := service.Sessions.OpenSession(ctx, sessionID)
	require.NoError(t, err)
	repo := &store.AgentFlowRunRepo{DB: db}
	before, err := repo.ListSessionRuns(ctx, sessionID, 100)
	require.NoError(t, err)

	preview, err := service.ForkPreview(ctx, projectID, sessionID, runID, "review", revision)
	require.NoError(t, err)
	assert.Equal(t, revision, preview.ToRevision)
	assert.Empty(t, preview.Carried, "a changed ancestor cannot be carried")
	reasons := map[string]string{}
	for _, item := range preview.Rerun {
		reasons[item.Task] = item.Reason
	}
	assert.Equal(t, "execution identity changed in the target revision", reasons["produce"])
	assert.Equal(t, "replayed from fromTask", reasons["review"])

	after, err := repo.ListSessionRuns(ctx, sessionID, 100)
	require.NoError(t, err)
	assert.Len(t, after, len(before), "a preview must not create a run")
}

// An unchanged ancestor is reported as carried, so the reader sees what is kept.
func TestForkPreviewReportsCarriedAncestor(t *testing.T) {
	service, projectID, sessionID, runID := forkServiceFixture(t)
	terminateSource(t, service, sessionID, runID)
	revision := publishSecondRevision(t, service, func(def *domain.FlowDefinition) {
		task := def.Tasks["review"]
		task.Goal = "Review differently"
		def.Tasks["review"] = task
	})
	preview, err := service.ForkPreview(context.Background(), projectID, sessionID, runID, "review", revision)
	require.NoError(t, err)
	assert.Equal(t, []string{"produce"}, preview.Carried)
}

// Without toRevision the preview describes today's fork: every completed ancestor
// is carried.
func TestForkPreviewOfTheSourceRevision(t *testing.T) {
	service, projectID, sessionID, runID := forkServiceFixture(t)
	terminateSource(t, service, sessionID, runID)
	preview, err := service.ForkPreview(context.Background(), projectID, sessionID, runID, "review", "")
	require.NoError(t, err)
	assert.Empty(t, preview.ToRevision)
	assert.Equal(t, []string{"produce"}, preview.Carried)
	require.Len(t, preview.Rerun, 1)
	assert.Equal(t, "review", preview.Rerun[0].Task)
}
