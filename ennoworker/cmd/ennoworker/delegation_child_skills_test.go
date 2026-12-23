package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/systemprompt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func childCatalogHero(tools ...string) *domain.FrozenHeroExecution {
	return &domain.FrozenHeroExecution{Handle: "reader", Version: 1, AllowedTools: tools}
}

func TestChildSkillCatalogDisabledWithoutRead(t *testing.T) {
	e := &agentExecutor{skillsDir: t.TempDir(), homeDir: t.TempDir(), sessionPath: t.TempDir(), sandbox: "bwrap"}
	snapDir, prompt, state, digest := e.childSkillCatalog(context.Background(),
		&domain.AgentRun{ID: "child-1"}, childCatalogHero("grep"), "", false, nil)
	assert.Empty(t, snapDir)
	assert.Empty(t, prompt)
	assert.Equal(t, domain.SkillCatalogDisabled, state)
	assert.Empty(t, digest)
}

func TestChildSkillCatalogMaterializesAndReusesTheParentSnapshotByDigest(t *testing.T) {
	skillsDir := t.TempDir()
	writePreloadSkill(t, skillsDir, "web-search", "WEB_BODY")
	e := &agentExecutor{
		skillsDir: skillsDir, homeDir: t.TempDir(), sessionPath: t.TempDir(), sandbox: "bwrap",
	}
	ctx := context.Background()

	// The parent materializes and promotes its snapshot.
	parentSnap, parentPrompt, parentState, parentDigest := e.childSkillCatalog(ctx,
		&domain.AgentRun{ID: "parent-1"}, childCatalogHero("read"), "", false, nil)
	require.Equal(t, domain.SkillCatalogMaterialized, parentState)
	require.NotEmpty(t, parentDigest)
	assert.Contains(t, parentPrompt, "<available_skills>")
	assert.Contains(t, parentPrompt, "web-search")
	assert.DirExists(t, parentSnap)

	// An identical child catalog promotes onto the parent's exact directory:
	// content addressing is the reuse mechanism, so a different whitelist can
	// never mount the parent's set by accident.
	childSnap, childPrompt, childState, childDigest := e.childSkillCatalog(ctx,
		&domain.AgentRun{ID: "child-1", ParentRunID: "parent-1"}, childCatalogHero("read"), "", false, nil)
	assert.Equal(t, parentSnap, childSnap)
	assert.Equal(t, parentDigest, childDigest)
	assert.Equal(t, domain.SkillCatalogMaterialized, childState)
	assert.Contains(t, childPrompt, "<available_skills>")
	assert.Contains(t, childPrompt, "web-search")
}

func TestChildSkillCatalogProjectSkillsRequireTrust(t *testing.T) {
	skillsDir := t.TempDir()
	projectRoot := t.TempDir()
	writePreloadSkill(t, filepath.Join(projectRoot, ".ennote", "skills"), "project-skill", "PROJECT_BODY")
	e := &agentExecutor{skillsDir: skillsDir, homeDir: t.TempDir(), sessionPath: t.TempDir(), sandbox: "bwrap"}
	ctx := context.Background()

	_, trustedPrompt, trustedState, _ := e.childSkillCatalog(ctx,
		&domain.AgentRun{ID: "child-t"}, childCatalogHero("read"), projectRoot, true, nil)
	require.Equal(t, domain.SkillCatalogMaterialized, trustedState)
	assert.Contains(t, trustedPrompt, "project-skill")

	_, untrustedPrompt, _, _ := e.childSkillCatalog(ctx,
		&domain.AgentRun{ID: "child-u"}, childCatalogHero("read"), projectRoot, false, nil)
	assert.NotContains(t, untrustedPrompt, "project-skill")
}

func TestHeroCatalogWhitelistSemantics(t *testing.T) {
	// No available bindings: full public catalog (nil filter).
	preloadOnly := &domain.FrozenHeroExecution{Skills: domain.HeroSkills{Entries: []domain.HeroSkillEntry{
		{SkillID: "pre", Mode: domain.HeroSkillPreload},
	}}}
	assert.Nil(t, heroCatalogWhitelist(preloadOnly, nil))
	assert.Nil(t, heroCatalogWhitelist(nil, nil))

	// Available present: preload ∪ available ∪ task skills.
	hero := &domain.FrozenHeroExecution{Skills: domain.HeroSkills{Entries: []domain.HeroSkillEntry{
		{SkillID: "pre", Mode: domain.HeroSkillPreload},
		{SkillID: "avail", Mode: domain.HeroSkillAvailable},
	}}}
	allowed := heroCatalogWhitelist(hero, domain.FrozenSkillRefs{{ID: "task"}})
	require.NotNil(t, allowed)
	assert.True(t, allowed["pre"])
	assert.True(t, allowed["avail"])
	assert.True(t, allowed["task"])
	assert.False(t, allowed["other"])
}

func TestDelegatedChildSegmentsCarryTheCatalogSection(t *testing.T) {
	executor := &agentExecutor{skillsDir: t.TempDir()}
	catalogPrompt := "<available_skills>\n- skill `web-search`: Search. Location: `/skills/web-search/SKILL.md`\n</available_skills>\n"
	segments, err := executor.delegatedChildSegments(childCatalogHero("read"), "Review.", nil, "task:child-1", catalogPrompt)
	require.NoError(t, err)
	var catalog *systemprompt.Segment
	for index := range segments {
		if segments[index].ID == "skills.catalog" {
			catalog = &segments[index]
		}
	}
	require.NotNil(t, catalog)
	assert.Equal(t, domain.PromptSectionSkillsCatalog, catalog.Kind)
	assert.Equal(t, "skills:catalog", catalog.Source)
	text, sections := systemprompt.Compose(segments)
	assert.Contains(t, text, "<available_skills>")
	found := false
	for _, section := range sections {
		if section.Kind == domain.PromptSectionSkillsCatalog {
			found = true
			assert.NotEmpty(t, section.Digest)
		}
	}
	assert.True(t, found)

	// No catalog prompt: no section (a Hero without read keeps the old shape).
	bare, err := executor.delegatedChildSegments(childCatalogHero("grep"), "Review.", nil, "task:child-2", "")
	require.NoError(t, err)
	for _, segment := range bare {
		assert.NotEqual(t, "skills.catalog", segment.ID)
	}
}
