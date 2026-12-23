package store_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// multiInstanceHero publishes one delegatable file Hero with the given
// authority; read_only Heroes may run several instances in parallel, mutation
// Heroes are confined to the single mutation lane.
func multiInstanceHero(t *testing.T, fixture *fileRunFixture, handle string, authority domain.HeroAuthority) string {
	t.Helper()
	tools := []string{"read"}
	ceiling := domain.PermissionDiscuss
	if authority == domain.HeroAuthorityWriteWorkspace {
		tools = []string{"read", "write"}
		ceiling = domain.PermissionAsk
	}
	document := &heroesource.Document{
		SchemaVersion: 1, Handle: handle, Name: handle,
		Description: "Multi-instance subject.", Positioning: "Independent", Icon: "bot", Color: "neutral",
		Model:  heroesource.ModelBinding{Ref: fixture.Stack.DefaultRef, ThinkingEffort: domain.ThinkingDefault, Fallbacks: []string{}},
		Skills: []heroesource.SkillBinding{}, Authority: authority,
		PermissionCeiling: ceiling, AllowedTools: tools,
		Context: heroesource.ContextPolicy{DefaultMode: domain.HeroContextTask,
			AllowedModes: []domain.HeroContextMode{domain.HeroContextTask}},
		Delegation: heroesource.DelegationPolicy{Admission: domain.DelegationAutoWithinBudget,
			AllowedCallerKinds: []string{"host"}, AllowedStrategies: []string{"single", "parallel"},
			MaxInvocationsPerParentRun: 16, MaxConcurrentInstances: 16,
			BudgetCeiling: heroesource.DelegationBudgetCeiling{MaxModelCalls: 4, MaxToolCalls: 8,
				MaxTotalTokens: 20000, MaxOutputTokens: 4000, MaxCostUSDMicros: 100000, MaxWallTimeMS: 120000}},
		OutputContract: "text-v1", MaxLoopIterations: 8, Prompt: "Do the task.",
	}
	require.NoError(t, createFileHero(t, fixture.Stack.Sources, document))
	return handle
}

func multiInstanceItem(t *testing.T, snapshot *store.DelegationHeroSnapshot, name string) store.CreateDelegationItemInput {
	t.Helper()
	definitionJSON, err := json.Marshal(snapshot.Definition)
	require.NoError(t, err)
	meta, err := store.NewDelegationHeroMeta(snapshot.VersionID, definitionJSON)
	require.NoError(t, err)
	meta.Handle = snapshot.HeroID
	meta.DisplayName = snapshot.HeroID
	meta.DelegationEpoch = snapshot.DelegationEpoch
	return store.CreateDelegationItemInput{
		Name: name, HeroVersionID: snapshot.VersionID,
		AssignmentJSON: json.RawMessage(`{"task":"inspect"}`), OutputContract: "text-v1",
		Budget: domain.BudgetCeilingJSON{MaxModelCalls: 4, MaxToolCalls: 8, MaxTotalTokens: 20000,
			MaxOutputTokens: 4000, MaxCostMicros: 100000, MaxWallTimeMS: 120000},
		HeroMeta: meta,
	}
}

func TestSameReadOnlyHeroTwiceRunsParallelChildren(t *testing.T) {
	fixture := newFileRunFixture(t, "multi-read")
	handle := multiInstanceHero(t, fixture, "parallel-reader", domain.HeroAuthorityReadOnly)
	delegations := fixture.Delegations()
	ctx := context.Background()
	parent := fixture.SubmitAndClaim(t, "multi-read")
	_, err := fixture.Runs.ResolveAndFreezeConfig(ctx, parent)
	require.NoError(t, err)

	snapshot, err := delegations.ResolveHeroForDelegation(ctx, fixture.SessionID, handle)
	require.NoError(t, err)
	group, items, children, err := delegations.CreateGroupWithChildren(ctx, store.CreateDelegationGroupInput{
		ParentRunID: parent.ID, ParentToolCallID: "call-0", Strategy: domain.DelegationStrategyParallel,
		ExecutionMode: domain.DelegationExecutionBackground,
		Items: []store.CreateDelegationItemInput{
			multiInstanceItem(t, snapshot, "first"), multiInstanceItem(t, snapshot, "second"),
		},
	}, fixture.SessionID)
	require.NoError(t, err)
	require.NotNil(t, group)
	assert.Len(t, items, 2)
	assert.Len(t, children, 2)
	assert.NotEqual(t, children[0].ID, children[1].ID)
}

func TestSameMutationHeroTwiceIsRefused(t *testing.T) {
	fixture := newFileRunFixture(t, "multi-mutation")
	handle := multiInstanceHero(t, fixture, "parallel-writer", domain.HeroAuthorityWriteWorkspace)
	delegations := fixture.Delegations()
	ctx := context.Background()
	parent := fixture.SubmitAndClaim(t, "multi-mutation")
	_, err := fixture.Runs.ResolveAndFreezeConfig(ctx, parent)
	require.NoError(t, err)

	snapshot, err := delegations.ResolveHeroForDelegation(ctx, fixture.SessionID, handle)
	require.NoError(t, err)
	_, _, _, err = delegations.CreateGroupWithChildren(ctx, store.CreateDelegationGroupInput{
		ParentRunID: parent.ID, ParentToolCallID: "call-0", Strategy: domain.DelegationStrategyParallel,
		ExecutionMode: domain.DelegationExecutionBackground,
		Items: []store.CreateDelegationItemInput{
			multiInstanceItem(t, snapshot, "first"), multiInstanceItem(t, snapshot, "second"),
		},
	}, fixture.SessionID)
	require.ErrorIs(t, err, store.ErrDelegationNotAuthorized)
	assert.Contains(t, err.Error(), "single mutation lane")
}
