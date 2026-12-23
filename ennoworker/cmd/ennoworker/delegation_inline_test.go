package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func inlineParentConfig(mode string, allowedTools []string) *domain.EffectiveRunConfig {
	configJSON, err := json.Marshal(domain.ToolPolicyConfig{Mode: mode, AllowedTools: allowedTools})
	if err != nil {
		panic(err)
	}
	return &domain.EffectiveRunConfig{
		ModelProfileID: "model-parent", ThinkingEffort: domain.ThinkingDefault,
		ToolPolicy: domain.PolicySnapshot{Config: configJSON},
	}
}

func inlineSpec(prompt string) *domain.InlineHeroSpec {
	return &domain.InlineHeroSpec{Prompt: prompt}
}

func TestSynthesizeInlineHeroDerivesEveryFactFromTheParent(t *testing.T) {
	ctx := context.Background()
	parent := inlineParentConfig("ask", nil)
	spec := domain.TaskSpec{Name: "review-auth", Goal: "Review the auth change.", Inline: inlineSpec("You are a security reviewer.")}

	snapshot, err := synthesizeInlineSnapshot(ctx, nil, parent, "run-1", spec)
	require.NoError(t, err)

	// Identity: inline:<parentRunID>:<taskName>@1, digest recomputable.
	assert.Equal(t, "review-auth", snapshot.HeroID)
	assert.Equal(t, "inline:run-1:review-auth@1", snapshot.VersionID)
	definitionJSON, err := json.Marshal(snapshot.Definition)
	require.NoError(t, err)
	meta, err := store.NewDelegationHeroMeta(snapshot.VersionID, definitionJSON)
	require.NoError(t, err)
	assert.Equal(t, "inline:run-1:review-auth", meta.ObjectID)
	assert.NotEmpty(t, meta.ConfigDigest)

	// Defaults: read-only, parent ceiling, default read tools, task_only,
	// auto admission, no further delegation capacity.
	definition := snapshot.Definition
	assert.Equal(t, domain.HeroAuthorityReadOnly, definition.Authority)
	assert.Equal(t, domain.PermissionAsk, definition.PermissionCeiling)
	assert.Equal(t, []string{"read", "ls", "grep", "find"}, definition.AllowedTools)
	assert.Equal(t, "model-parent", definition.ModelBinding.ModelProfileID)
	assert.Equal(t, []domain.HeroContextMode{domain.HeroContextTask}, definition.ContextPolicy.AllowedModes)
	assert.Equal(t, domain.DelegationAutoWithinBudget, definition.DelegationPolicy.Admission)
	assert.Equal(t, 1, definition.DelegationPolicy.MaxInvocationsPerParentRun)
	assert.Equal(t, 1, definition.DelegationPolicy.MaxConcurrentInstances)
	assert.Equal(t, "text-v1", definition.OutputContract)
	assert.Equal(t, "You are a security reviewer.", definition.HeroPrompt)
}

func TestSynthesizeInlineHeroWriteRequiresParentWritePermission(t *testing.T) {
	ctx := context.Background()
	spec := domain.TaskSpec{Name: "writer", Inline: &domain.InlineHeroSpec{Prompt: "Write it.", Write: true}}

	// ask parent that may write: authority granted, ceiling stays the parent's.
	snapshot, err := synthesizeInlineSnapshot(ctx, nil, inlineParentConfig("ask", nil), "run-1", spec)
	require.NoError(t, err)
	assert.Equal(t, domain.HeroAuthorityWriteWorkspace, snapshot.Definition.Authority)
	assert.Equal(t, domain.PermissionAsk, snapshot.Definition.PermissionCeiling)

	// discuss parent: always read-only even with an explicit write request.
	snapshot, err = synthesizeInlineSnapshot(ctx, nil, inlineParentConfig("discuss", nil), "run-1", spec)
	require.NoError(t, err)
	assert.Equal(t, domain.HeroAuthorityReadOnly, snapshot.Definition.Authority)

	// ask parent whose policy excludes the write tool: no write authority.
	snapshot, err = synthesizeInlineSnapshot(ctx, nil, inlineParentConfig("ask", []string{"read", "grep"}), "run-1", spec)
	require.NoError(t, err)
	assert.Equal(t, domain.HeroAuthorityReadOnly, snapshot.Definition.Authority)
}

func TestSynthesizeInlineHeroToolsIntersectTheParentSet(t *testing.T) {
	ctx := context.Background()
	parent := inlineParentConfig("ask", []string{"read", "grep"})

	// Partial overlap keeps the overlap; the parent's ceiling is never widened.
	spec := domain.TaskSpec{Name: "t", Inline: &domain.InlineHeroSpec{Prompt: "p", AllowedTools: []string{"read", "bash"}}}
	snapshot, err := synthesizeInlineSnapshot(ctx, nil, parent, "run-1", spec)
	require.NoError(t, err)
	assert.Equal(t, []string{"read"}, snapshot.Definition.AllowedTools)

	// No overlap at all is refused, not silently widened.
	spec.Inline.AllowedTools = []string{"bash", "write"}
	_, err = synthesizeInlineSnapshot(ctx, nil, parent, "run-1", spec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no tool the parent Run may use")
}

func TestInlineSpecShapeRules(t *testing.T) {
	ctx := context.Background()
	parent := inlineParentConfig("ask", nil)

	_, err := synthesizeInlineSnapshot(ctx, nil, parent, "run-1",
		domain.TaskSpec{Name: "t", Inline: inlineSpec("   ")})
	require.Error(t, err)

	long := make([]byte, inlinePromptMaxBytes+1)
	for i := range long {
		long[i] = 'x'
	}
	_, err = synthesizeInlineSnapshot(ctx, nil, parent, "run-1",
		domain.TaskSpec{Name: "t", Inline: inlineSpec(string(long))})
	require.Error(t, err)
}

func TestInlineTasksAreIndependentObjectsForCounting(t *testing.T) {
	ctx := context.Background()
	parent := inlineParentConfig("ask", nil)
	first, err := synthesizeInlineSnapshot(ctx, nil, parent, "run-1",
		domain.TaskSpec{Name: "alpha", Inline: inlineSpec("p")})
	require.NoError(t, err)
	second, err := synthesizeInlineSnapshot(ctx, nil, parent, "run-1",
		domain.TaskSpec{Name: "beta", Inline: inlineSpec("p")})
	require.NoError(t, err)
	assert.NotEqual(t, first.VersionID, second.VersionID)
	// The counting query groups by the prefix before '@': distinct objects.
	assert.NotEqual(t, first.VersionID[:len(first.VersionID)-2], second.VersionID[:len(second.VersionID)-2])
}
func TestInlineApprovalPreviewShowsTheHostAuthorship(t *testing.T) {
	spec := domain.TaskSpec{
		Name: "review-auth", Goal: "Review the auth change.",
		Inline: &domain.InlineHeroSpec{
			Prompt: "You are a security reviewer.\nInspect the diff.\nReport evidence.\nFourth line is cut.",
			Model:  "provider/fast", AllowedTools: []string{"read", "grep"}, Write: true,
		},
	}
	preview := spec.Inline.Preview()
	require.NotNil(t, preview)
	assert.Contains(t, preview.PromptSummary, "You are a security reviewer.")
	assert.NotContains(t, preview.PromptSummary, "Fourth line")
	assert.Equal(t, "provider/fast", preview.Model)
	assert.Equal(t, []string{"read", "grep"}, preview.AllowedTools)
	assert.True(t, preview.Write)

	// Defaults when the Host named nothing.
	bare := (&domain.InlineHeroSpec{Prompt: "p"}).Preview()
	assert.Equal(t, domain.InlineDefaultTools, bare.AllowedTools)
	assert.False(t, bare.Write)
	assert.Nil(t, (*domain.InlineHeroSpec)(nil).Preview())
}
