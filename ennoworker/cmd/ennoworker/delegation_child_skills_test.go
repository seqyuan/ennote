package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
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
		&domain.AgentRun{ID: "child-1"}, childCatalogHero("grep"))
	assert.Empty(t, snapDir)
	assert.Empty(t, prompt)
	assert.Equal(t, domain.SkillCatalogDisabled, state)
	assert.Empty(t, digest)
}

func TestChildSkillCatalogMaterializesAndReusesTheParentSnapshot(t *testing.T) {
	db, _, session := newSessionDB(t)
	skillsDir := t.TempDir()
	writePreloadSkill(t, skillsDir, "web-search", "WEB_BODY")
	e := &agentExecutor{
		db: db, skillsDir: skillsDir, homeDir: t.TempDir(), sessionPath: t.TempDir(),
		sandbox: "bwrap", runs: &store.RunRepo{DB: db},
	}
	ctx := context.Background()

	// The parent materializes and promotes its snapshot.
	parentSnap, parentPrompt, parentState, parentDigest := e.childSkillCatalog(ctx,
		&domain.AgentRun{ID: "parent-1"}, childCatalogHero("read"))
	require.Equal(t, domain.SkillCatalogMaterialized, parentState)
	require.NotEmpty(t, parentDigest)
	assert.Contains(t, parentPrompt, "<available_skills>")
	assert.Contains(t, parentPrompt, "web-search")
	assert.DirExists(t, parentSnap)

	// Record the parent's frozen catalog state the way the freeze path does.
	snapshotJSON, err := json.Marshal(domain.SystemPromptSnapshot{
		Version: 1, Digest: "sha256:parent", SkillCatalogState: domain.SkillCatalogMaterialized,
		SkillCatalogDigest: parentDigest,
	})
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO agent_runs
		(id,session_id,run_kind,status,parent_run_id,root_run_id,execution_depth,publish_mode,commit_format_version,created_at,system_prompt_snapshot_json)
		VALUES('parent-1',?,'delegated_agent','running','parent-1','parent-1',1,'private_to_parent',2,?,?)`,
		session.ID, time.Now().UTC().Format(time.RFC3339Nano), string(snapshotJSON))
	require.NoError(t, err)

	// The child reuses the exact same directory and digest.
	childSnap, childPrompt, childState, childDigest := e.childSkillCatalog(ctx,
		&domain.AgentRun{ID: "child-1", ParentRunID: "parent-1"}, childCatalogHero("read"))
	assert.Equal(t, parentSnap, childSnap)
	assert.Equal(t, parentDigest, childDigest)
	assert.Equal(t, domain.SkillCatalogMaterialized, childState)
	assert.Contains(t, childPrompt, "<available_skills>")
	assert.Contains(t, childPrompt, "web-search")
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
