package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/seqyuan/ennote/ennoworker/internal/systemprompt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func catalogHeroDocument(handle, description string, admission domain.DelegationAdmission,
	modes []domain.HeroContextMode, modelRef string) *heroesource.Document {
	return &heroesource.Document{
		SchemaVersion: 1, Handle: handle, Name: handle,
		Description: description, Positioning: "Independent", Icon: "bot", Color: "neutral",
		Model:  heroesource.ModelBinding{Ref: modelRef, ThinkingEffort: domain.ThinkingDefault, Fallbacks: []string{}},
		Skills: []heroesource.SkillBinding{}, Authority: domain.HeroAuthorityReadOnly,
		PermissionCeiling: domain.PermissionDiscuss, AllowedTools: []string{"read"},
		Context: heroesource.ContextPolicy{DefaultMode: modes[0], AllowedModes: modes},
		Delegation: heroesource.DelegationPolicy{Admission: admission,
			AllowedCallerKinds: []string{"host"}, AllowedStrategies: []string{"single"},
			MaxInvocationsPerParentRun: 2, MaxConcurrentInstances: 1,
			BudgetCeiling: heroesource.DelegationBudgetCeiling{MaxModelCalls: 4, MaxToolCalls: 8,
				MaxTotalTokens: 20000, MaxOutputTokens: 4000, MaxWallTimeMS: 120000}},
		OutputContract: "text-v1", MaxLoopIterations: 8, Prompt: "Do the task.",
	}
}

func publishCatalogHero(t *testing.T, sources *globalsource.Store, document *heroesource.Document) {
	t.Helper()
	_, _, err := sources.CreateHero(document)
	require.NoError(t, err)
	_, err = sources.PublishHeroRevision(document.Handle)
	require.NoError(t, err)
}

func TestDelegatableCatalogListsOnlyDelegatableHeroes(t *testing.T) {
	db, _, _ := newSessionDB(t)
	sources, _, modelID, _ := setupExecutorFileHeroDelegation(t)
	taskModes := []domain.HeroContextMode{domain.HeroContextTask}

	publishCatalogHero(t, sources, catalogHeroDocument("zebra-auto", "Zebra review.", domain.DelegationAutoWithinBudget, taskModes, modelID))
	publishCatalogHero(t, sources, catalogHeroDocument("approval-hero", "Needs approval.", domain.DelegationApprovalRequired, taskModes, modelID))
	publishCatalogHero(t, sources, catalogHeroDocument("deny-hero", "Never delegated.", domain.DelegationDeny, taskModes, modelID))
	publishCatalogHero(t, sources, catalogHeroDocument("room-hero", "Room only.", domain.DelegationAutoWithinBudget,
		[]domain.HeroContextMode{domain.HeroContextRoom}, modelID))
	publishCatalogHero(t, sources, catalogHeroDocument("killed-hero", "Switched off.", domain.DelegationAutoWithinBudget, taskModes, modelID))
	_, err := sources.SetHeroDelegationControl("killed-hero", false)
	require.NoError(t, err)

	e := &agentExecutor{db: db, runs: &store.RunRepo{DB: db, HeroSources: sources}}
	block, err := e.buildDelegatableHeroCatalog(context.Background(), &domain.AgentRun{ID: "run-1"})
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(block, "<delegatable_heroes>\n"))
	assert.True(t, strings.HasSuffix(block, "</delegatable_heroes>"))
	assert.Contains(t, block, "`approval-hero`: Needs approval.")
	assert.Contains(t, block, "`zebra-auto`: Zebra review.")
	assert.NotContains(t, block, "deny-hero")
	assert.NotContains(t, block, "room-hero")
	assert.NotContains(t, block, "killed-hero")
	// Deterministic handle order.
	assert.Less(t, strings.Index(block, "`approval-hero`"), strings.Index(block, "`zebra-auto`"))
	// Decision facts the Host needs.
	assert.Contains(t, block, "authority=read_only admission=approval_required parallel=no")
	assert.Contains(t, block, "invocations=2 concurrency=1 budget={models:4,tools:8,tokens:20000,wall:120s}")

	// Re-enabling the killed Hero brings it back without a publish.
	_, err = sources.SetHeroDelegationControl("killed-hero", true)
	require.NoError(t, err)
	block, err = e.buildDelegatableHeroCatalog(context.Background(), &domain.AgentRun{ID: "run-1"})
	require.NoError(t, err)
	assert.Contains(t, block, "`killed-hero`")
}

func TestDelegatableCatalogEmptyWhenNothingIsDelegatable(t *testing.T) {
	db, _, _ := newSessionDB(t)
	sources, _, modelID, _ := setupExecutorFileHeroDelegation(t)
	publishCatalogHero(t, sources, catalogHeroDocument("deny-hero", "Never.", domain.DelegationDeny,
		[]domain.HeroContextMode{domain.HeroContextTask}, modelID))
	e := &agentExecutor{db: db, runs: &store.RunRepo{DB: db, HeroSources: sources}}
	block, err := e.buildDelegatableHeroCatalog(context.Background(), &domain.AgentRun{ID: "run-1"})
	require.NoError(t, err)
	assert.Empty(t, block)
}

func TestRenderDelegatableCatalogTruncationIsExplicit(t *testing.T) {
	entries := make([]delegatableHero, 0, 60)
	for i := 0; i < 60; i++ {
		entries = append(entries, delegatableHero{
			handle: fmt.Sprintf("hero-%02d", i), description: "d",
			authority: domain.HeroAuthorityReadOnly, admission: domain.DelegationAutoWithinBudget,
			invocations: 1, concurrency: 1,
		})
	}
	block := renderDelegatableCatalog(entries)
	assert.Equal(t, 50, strings.Count(block, "- hero `"))
	assert.Contains(t, block, "…and 10 more Heroes not listed.")

	// The byte cap also truncates explicitly, even below the entry cap.
	long := make([]delegatableHero, 0, 10)
	for i := 0; i < 10; i++ {
		long = append(long, delegatableHero{
			handle: fmt.Sprintf("long-%02d", i), description: strings.Repeat("x", 4096),
			authority: domain.HeroAuthorityReadOnly, admission: domain.DelegationAutoWithinBudget,
		})
	}
	block = renderDelegatableCatalog(long)
	assert.LessOrEqual(t, len(block), delegatableCatalogMaxBytes+256)
	assert.Contains(t, block, "more Heroes not listed.")
}
func TestDelegatableCatalogSectionFreezesIdentity(t *testing.T) {
	block := renderDelegatableCatalog([]delegatableHero{{
		handle: "reviewer", description: "Reviews.",
		authority: domain.HeroAuthorityReadOnly, admission: domain.DelegationAutoWithinBudget,
		parallel: true, invocations: 2, concurrency: 1,
	}})
	require.NotEmpty(t, block)
	text := block + "\n\n"
	prompt, sections := systemprompt.Compose([]systemprompt.Segment{{
		ID: "heroes.catalog", Kind: domain.PromptSectionHeroCatalog,
		Source: "heroes:catalog", Text: text,
	}})
	require.Len(t, sections, 1)
	assert.Equal(t, "heroes.catalog", sections[0].ID)
	assert.Equal(t, domain.PromptSectionHeroCatalog, sections[0].Kind)
	assert.Equal(t, "heroes:catalog", sections[0].Source)
	assert.Equal(t, len(text), sections[0].Bytes)
	assert.NotEmpty(t, sections[0].Digest)
	assert.Contains(t, prompt, block)
}
