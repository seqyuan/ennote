package store_test

import (
	"context"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Task skills pinned at creation must reach the child as digest-pinned refs,
// the same guarantee Agent Flow task skills already carry.
func TestDelegationItemTaskSkillsArePinnedForTheChild(t *testing.T) {
	delegations, _, submission := setupRootBudgetParent(t, "task-skill-pin")
	ctx := context.Background()
	item := explorerItem()
	item.FrozenSkills = domain.FrozenSkillRefs{{ID: "web-search", Digest: "sha256:abc123"}}
	group, _, children, err := delegations.CreateGroupWithChildren(ctx, store.CreateDelegationGroupInput{
		ParentRunID: submission.Run.ID, ParentToolCallID: "call-1", Strategy: domain.DelegationStrategySingle,
		ExecutionMode: domain.DelegationExecutionBackground,
		Items:         []store.CreateDelegationItemInput{item},
	}, submission.Run.SessionID)
	require.NoError(t, err)
	require.Len(t, children, 1)
	_ = group

	refs, err := delegations.TaskFrozenSkillsForChildRun(ctx, children[0].ID)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	assert.Equal(t, "web-search", refs[0].ID)
	assert.Equal(t, "sha256:abc123", refs[0].Digest)
}
