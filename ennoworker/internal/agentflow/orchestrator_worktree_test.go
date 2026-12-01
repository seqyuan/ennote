package agentflow

import (
	"context"
	"errors"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// isolationDef is threeTaskDef with the worktree opt-in and a scoped writer.
// The non-writer nodes are marked read-only exactly as the production freeze
// does (ReadOnly == no writes scope).
func isolationDef(t *testing.T) (*domain.FlowDefinition, *fakeStore) {
	t.Helper()
	return isolationDefWith(t, nil)
}

// isolationDefWith applies mutate BEFORE the freeze: the orchestrator decodes
// the frozen version, so a mutation after newFakeStore never reaches it.
func isolationDefWith(t *testing.T, mutate func(*domain.FlowDefinition)) (*domain.FlowDefinition, *fakeStore) {
	t.Helper()
	def := threeTaskDef()
	def.Parallelism = &domain.FlowParallelism{Isolation: domain.FlowIsolationWorktree}
	producer := def.Tasks["producer"]
	producer.Writes = []string{"src/**"}
	def.Tasks["producer"] = producer
	if mutate != nil {
		mutate(def)
	}
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	for _, node := range fake.nodes {
		node.ReadOnly = len(def.Tasks[node.Handle].Writes) == 0
	}
	return def, fake
}

func nodeByHandle(t *testing.T, fake *fakeStore, handle string) *domain.RunAgentFlowNode {
	t.Helper()
	for _, node := range fake.nodes {
		if node.Handle == handle {
			return node
		}
	}
	t.Fatalf("node %q not found", handle)
	return nil
}

func TestDispatchProvisionsWorktreeAndCarriesIt(t *testing.T) {
	_, fake := isolationDef(t)
	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	want := &domain.FlowWorktree{Root: "/home/u/.ennote/runtime/worktrees/flow-run-1/producer",
		Branch: "ennote/flow-run-1/producer/task", BaseCommit: "abc123"}
	var provisioned []string
	orch.ProvisionWorktree = func(ctx context.Context, sessionID, flowRunID string, node *domain.RunAgentFlowNode) (*domain.FlowWorktree, error) {
		assert.Equal(t, "session-1", sessionID)
		assert.Equal(t, "flow-run-1", flowRunID)
		provisioned = append(provisioned, node.Handle)
		return want, nil
	}
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	assert.Equal(t, []string{"producer"}, provisioned, "only the writer task is provisioned")
	require.Len(t, children.created, 2)
	assert.Equal(t, want, children.created[0].Worktree, "the assignment must reach child materialization")
	assert.Nil(t, children.created[1].Worktree, "the read-only reviewer stays canonical")
	// Settlement clears the fact in the completed CAS: a settled node must not
	// still claim a worktree that merge/remove already took away.
	assert.Nil(t, nodeByHandle(t, fake, "producer").Worktree, "the completed checkpoint clears the worktree fact")
	assert.Nil(t, nodeByHandle(t, fake, "reviewer").Worktree)
}

func TestProvisionFailureFailsClosed(t *testing.T) {
	_, fake := isolationDef(t)
	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.ProvisionWorktree = func(ctx context.Context, sessionID, flowRunID string, node *domain.RunAgentFlowNode) (*domain.FlowWorktree, error) {
		return nil, errors.New("git worktree add exploded")
	}
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))
	assert.Empty(t, children.created, "a failed provision must not dispatch an unisolated child")
	node := nodeByHandle(t, fake, "producer")
	assert.Equal(t, domain.FlowNodeFailed, node.TerminalState)
	assert.Equal(t, "worktree_provision_failed", node.ErrorCode)
	assert.Nil(t, node.Worktree)
	run, _ := fake.GetRun(context.Background(), "flow-run-1")
	assert.Contains(t, run.TerminalReason, "worktree isolation failed")
}

func TestProvisionNilFallsBackToCanonical(t *testing.T) {
	_, fake := isolationDef(t)
	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	calls := 0
	orch.ProvisionWorktree = func(ctx context.Context, sessionID, flowRunID string, node *domain.RunAgentFlowNode) (*domain.FlowWorktree, error) {
		calls++
		return nil, nil
	}
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	assert.Equal(t, 1, calls)
	assert.Nil(t, children.created[0].Worktree, "a nil assignment is the shared-workspace fallback")
	assert.Nil(t, nodeByHandle(t, fake, "producer").Worktree)
}

func TestNoProvisionerFallsBackToCanonical(t *testing.T) {
	_, fake := isolationDef(t)
	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	assert.Nil(t, children.created[0].Worktree)
}

func TestIsolationOffNeverProvisions(t *testing.T) {
	def := threeTaskDef()
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.ProvisionWorktree = func(ctx context.Context, sessionID, flowRunID string, node *domain.RunAgentFlowNode) (*domain.FlowWorktree, error) {
		t.Error("provisioner must not run without the opt-in")
		return nil, nil
	}
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	assert.Nil(t, children.created[0].Worktree)
}

func TestReadOnlyTaskNeverProvisions(t *testing.T) {
	_, fake := isolationDef(t)
	nodeByHandle(t, fake, "producer").ReadOnly = true
	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.ProvisionWorktree = func(ctx context.Context, sessionID, flowRunID string, node *domain.RunAgentFlowNode) (*domain.FlowWorktree, error) {
		t.Errorf("read-only task %q must not be provisioned", node.Handle)
		return nil, nil
	}
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	assert.Nil(t, children.created[0].Worktree)
}
