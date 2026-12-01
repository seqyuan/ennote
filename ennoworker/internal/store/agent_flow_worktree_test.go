package store_test

import (
	"context"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNodeWorktreeRoundTrip(t *testing.T) {
	flowRuns, runID, handle := acceptanceRunFixture(t)
	ctx := context.Background()
	node := nodeByHandle(t, flowRuns, runID, handle)
	require.Nil(t, node.Worktree, "a fresh node has no worktree assignment")

	want := &domain.FlowWorktree{Root: "/home/u/.ennote/runtime/worktrees/run-1/producer",
		Branch: "ennote/run-1/producer/task", BaseCommit: "abc123"}
	updated, err := flowRuns.UpdateNode(ctx, runID, store.NodeUpdate{
		TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeRunning, ChildRunID: "child-1", Worktree: want,
	})
	require.NoError(t, err)
	assert.Equal(t, want, updated.Worktree, "the dispatch CAS records the worktree with the child id")

	got, err := flowRuns.GetNode(ctx, runID, node.TaskIndex)
	require.NoError(t, err)
	assert.Equal(t, want, got.Worktree)

	// nil leaves the column alone: a later checkpoint must not drop the fact.
	updated, err = flowRuns.UpdateNode(ctx, runID, store.NodeUpdate{
		TaskIndex: node.TaskIndex, SetState: domain.FlowNodeRunning, GoalText: "resolved goal",
	})
	require.NoError(t, err)
	assert.Equal(t, want, updated.Worktree)

	nodes, err := flowRuns.ListNodes(ctx, runID)
	require.NoError(t, err)
	for _, listed := range nodes {
		if listed.TaskIndex == node.TaskIndex {
			assert.Equal(t, want, listed.Worktree)
		} else {
			assert.Nil(t, listed.Worktree)
		}
	}
}

// The terminal CAS clears the assignment: a settled node must not still claim
// a worktree that settlement removed, while a non-terminal write leaves it.
func TestNodeWorktreeClearOnSettlement(t *testing.T) {
	flowRuns, runID, handle := acceptanceRunFixture(t)
	ctx := context.Background()
	node := nodeByHandle(t, flowRuns, runID, handle)
	want := &domain.FlowWorktree{Root: "/home/u/.ennote/runtime/worktrees/run-1/producer",
		Branch: "ennote/run-1/producer/task", BaseCommit: "abc123"}
	_, err := flowRuns.UpdateNode(ctx, runID, store.NodeUpdate{
		TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeRunning, ChildRunID: "child-1", Worktree: want,
	})
	require.NoError(t, err)

	updated, err := flowRuns.UpdateNode(ctx, runID, store.NodeUpdate{
		TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeRunning},
		SetState: domain.FlowNodeCompleted, ClearWorktree: true,
	})
	require.NoError(t, err)
	assert.Nil(t, updated.Worktree, "the completed CAS clears the worktree fact")
	got, err := flowRuns.GetNode(ctx, runID, node.TaskIndex)
	require.NoError(t, err)
	assert.Nil(t, got.Worktree)
}

func TestWorktreeForChildCarriesFrozenAssignment(t *testing.T) {
	delegations, _, submission := setupDelegationParent(t)
	ctx := context.Background()

	want := &domain.FlowWorktree{Root: "/home/u/.ennote/runtime/worktrees/run-1/producer",
		Branch: "ennote/run-1/producer/task", BaseCommit: "abc123"}
	item := explorerItem()
	item.Worktree = want
	group, err := delegations.CreateGroup(ctx, store.CreateDelegationGroupInput{
		ParentRunID: submission.Run.ID, ParentToolCallID: "call-wt", Strategy: domain.DelegationStrategySingle,
		Items: []store.CreateDelegationItemInput{item},
	})
	require.NoError(t, err)
	items, err := delegations.ListItems(ctx, group.ID)
	require.NoError(t, err)
	child, err := delegations.CreateChildRun(ctx, store.CreateChildRunInput{
		ParentRunID: submission.Run.ID, ItemID: items[0].ID, SessionID: submission.Run.SessionID,
	})
	require.NoError(t, err)

	got, err := delegations.WorktreeForChild(ctx, child.ID)
	require.NoError(t, err)
	assert.Equal(t, want, got, "the executor must read the same fact the dispatcher froze")

	// An unknown child is not an error: the caller already loaded the assignment.
	got, err = delegations.WorktreeForChild(ctx, "no-such-child")
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestWorktreeForChildNilWithoutIsolation(t *testing.T) {
	delegations, _, submission := setupDelegationParent(t)
	ctx := context.Background()
	// A model-authored delegation carries no worktree: the child stays canonical.
	plain, err := delegations.CreateGroup(ctx, store.CreateDelegationGroupInput{
		ParentRunID: submission.Run.ID, ParentToolCallID: "call-plain", Strategy: domain.DelegationStrategySingle,
		Items: []store.CreateDelegationItemInput{explorerItem()},
	})
	require.NoError(t, err)
	plainItems, err := delegations.ListItems(ctx, plain.ID)
	require.NoError(t, err)
	plainChild, err := delegations.CreateChildRun(ctx, store.CreateChildRunInput{
		ParentRunID: submission.Run.ID, ItemID: plainItems[0].ID, SessionID: submission.Run.SessionID,
	})
	require.NoError(t, err)
	got, err := delegations.WorktreeForChild(ctx, plainChild.ID)
	require.NoError(t, err)
	assert.Nil(t, got)
}
