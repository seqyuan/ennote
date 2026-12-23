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

// killSwitchHero publishes one delegatable file Hero and returns its handle.
func killSwitchHero(t *testing.T, fixture *fileRunFixture) string {
	t.Helper()
	document := &heroesource.Document{
		SchemaVersion: 1, Handle: "switch-hero", Name: "Switch",
		Description: "Kill-switch subject.", Positioning: "Independent", Icon: "bot", Color: "neutral",
		Model:  heroesource.ModelBinding{Ref: fixture.Stack.DefaultRef, ThinkingEffort: domain.ThinkingDefault, Fallbacks: []string{}},
		Skills: []heroesource.SkillBinding{}, Authority: domain.HeroAuthorityReadOnly,
		PermissionCeiling: domain.PermissionDiscuss, AllowedTools: []string{"read"},
		Context: heroesource.ContextPolicy{DefaultMode: domain.HeroContextTask,
			AllowedModes: []domain.HeroContextMode{domain.HeroContextTask}},
		Delegation: heroesource.DelegationPolicy{Admission: domain.DelegationAutoWithinBudget,
			AllowedCallerKinds: []string{"host"}, AllowedStrategies: []string{"single", "parallel"},
			MaxInvocationsPerParentRun: 16, MaxConcurrentInstances: 16,
			BudgetCeiling: heroesource.DelegationBudgetCeiling{MaxModelCalls: 4, MaxToolCalls: 8,
				MaxTotalTokens: 20000, MaxOutputTokens: 4000, MaxCostUSDMicros: 100000, MaxWallTimeMS: 120000}},
		OutputContract: "text-v1", MaxLoopIterations: 8, Prompt: "Read the file.",
	}
	require.NoError(t, createFileHero(t, fixture.Stack.Sources, document))
	return document.Handle
}

// killSwitchItem freezes one delegation item from a resolved snapshot, the way
// the Host delegation executor does (definition JSON + meta + observed epoch).
func killSwitchItem(t *testing.T, snapshot *store.DelegationHeroSnapshot, name string) store.CreateDelegationItemInput {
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

func TestKillSwitchFreezesEpochAndRevokesStaleSnapshots(t *testing.T) {
	fixture := newFileRunFixture(t, "kill-switch")
	handle := killSwitchHero(t, fixture)
	delegations := fixture.Delegations()
	ctx := context.Background()

	parent := fixture.SubmitAndClaim(t, "kill-switch")
	_, err := fixture.Runs.ResolveAndFreezeConfig(ctx, parent)
	require.NoError(t, err)

	// Default state: enabled at epoch 0, and the snapshot carries it.
	snapshot, err := delegations.ResolveHeroForDelegation(ctx, fixture.SessionID, handle)
	require.NoError(t, err)
	assert.True(t, snapshot.DelegationEnabled)
	assert.Equal(t, 0, snapshot.DelegationEpoch)

	group, _, _, err := delegations.CreateGroupWithChildren(ctx, store.CreateDelegationGroupInput{
		ParentRunID: parent.ID, ParentToolCallID: "call-0", Strategy: domain.DelegationStrategySingle,
		ExecutionMode: domain.DelegationExecutionBackground,
		Items:         []store.CreateDelegationItemInput{killSwitchItem(t, snapshot, "before")},
	}, fixture.SessionID)
	require.NoError(t, err)
	require.NotNil(t, group)

	// Disable: the resolve path reports it (the pre-tool gate reads this), and
	// a parent holding the pre-disable snapshot is refused at creation.
	_, err = fixture.Stack.Sources.SetHeroDelegationControl(handle, false)
	require.NoError(t, err)
	disabledSnapshot, err := delegations.ResolveHeroForDelegation(ctx, fixture.SessionID, handle)
	require.NoError(t, err)
	assert.False(t, disabledSnapshot.DelegationEnabled)

	_, _, _, err = delegations.CreateGroupWithChildren(ctx, store.CreateDelegationGroupInput{
		ParentRunID: parent.ID, ParentToolCallID: "call-1", Strategy: domain.DelegationStrategySingle,
		ExecutionMode: domain.DelegationExecutionBackground,
		Items:         []store.CreateDelegationItemInput{killSwitchItem(t, snapshot, "stale")},
	}, fixture.SessionID)
	require.ErrorIs(t, err, store.ErrHeroDelegationRevoked)
	assert.Equal(t, domain.ErrorHeroDelegationRevoked, domain.ErrorCodeOf(err))

	// Re-enable: the epoch advanced, so the OLD snapshot stays revoked even
	// though the switch is on again — an old parent cannot regain permission.
	_, err = fixture.Stack.Sources.SetHeroDelegationControl(handle, true)
	require.NoError(t, err)
	_, _, _, err = delegations.CreateGroupWithChildren(ctx, store.CreateDelegationGroupInput{
		ParentRunID: parent.ID, ParentToolCallID: "call-2", Strategy: domain.DelegationStrategySingle,
		ExecutionMode: domain.DelegationExecutionBackground,
		Items:         []store.CreateDelegationItemInput{killSwitchItem(t, snapshot, "old-parent")},
	}, fixture.SessionID)
	require.ErrorIs(t, err, store.ErrHeroDelegationRevoked)

	// A snapshot frozen AFTER the re-enable carries the new epoch and passes.
	freshSnapshot, err := delegations.ResolveHeroForDelegation(ctx, fixture.SessionID, handle)
	require.NoError(t, err)
	assert.True(t, freshSnapshot.DelegationEnabled)
	assert.Equal(t, 2, freshSnapshot.DelegationEpoch)
	group, _, _, err = delegations.CreateGroupWithChildren(ctx, store.CreateDelegationGroupInput{
		ParentRunID: parent.ID, ParentToolCallID: "call-3", Strategy: domain.DelegationStrategySingle,
		ExecutionMode: domain.DelegationExecutionBackground,
		Items:         []store.CreateDelegationItemInput{killSwitchItem(t, freshSnapshot, "fresh")},
	}, fixture.SessionID)
	require.NoError(t, err)
	require.NotNil(t, group)
}

func TestKillSwitchIdempotentEnableKeepsFrozenSnapshotsValid(t *testing.T) {
	fixture := newFileRunFixture(t, "kill-switch-idempotent")
	handle := killSwitchHero(t, fixture)
	delegations := fixture.Delegations()
	ctx := context.Background()

	parent := fixture.SubmitAndClaim(t, "kill-switch-idempotent")
	_, err := fixture.Runs.ResolveAndFreezeConfig(ctx, parent)
	require.NoError(t, err)

	snapshot, err := delegations.ResolveHeroForDelegation(ctx, fixture.SessionID, handle)
	require.NoError(t, err)

	// Writing the already-current value must not bump the epoch: the frozen
	// snapshot stays admissible.
	_, err = fixture.Stack.Sources.SetHeroDelegationControl(handle, true)
	require.NoError(t, err)
	group, _, _, err := delegations.CreateGroupWithChildren(ctx, store.CreateDelegationGroupInput{
		ParentRunID: parent.ID, ParentToolCallID: "call-0", Strategy: domain.DelegationStrategySingle,
		ExecutionMode: domain.DelegationExecutionBackground,
		Items:         []store.CreateDelegationItemInput{killSwitchItem(t, snapshot, "still-valid")},
	}, fixture.SessionID)
	require.NoError(t, err)
	require.NotNil(t, group)
}

func TestTaskNamesAreAlwaysUniqueWithinABatch(t *testing.T) {
	// No depends declared: duplicate names used to be legal for flat parallel
	// batches; they now collide in inline object ids and the UI, so the
	// topology gate refuses them up front.
	err := store.ValidateTaskTopology([]domain.TaskSpec{
		{Name: "same", Hero: "explorer"}, {Name: "same", Hero: "explorer"},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate task name")
	assert.Equal(t, domain.ErrorDelegationDagInvalid, domain.ErrorCodeOf(err))
}
