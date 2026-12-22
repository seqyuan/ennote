package skillsmgmt

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeSkill(t *testing.T, dir, skillJSON, skillMD string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	if skillJSON != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "skill.json"), []byte(skillJSON), 0o644))
	}
	if skillMD != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(skillMD), 0o644))
	}
	return dir
}

func TestListMergesUserAndBuiltinAndAnnotates(t *testing.T) {
	home := t.TempDir()
	userRoot := filepath.Join(home, ".pi", "agent", "skills")
	builtinRoot := filepath.Join(home, "builtin")

	// User root: one pi-style SKILL.md-only skill + one skill.json skill.
	writeSkill(t, filepath.Join(userRoot, "brave-search"), "",
		"---\nname: brave-search\ndescription: Search the web.\n---\n\nbody\n")
	writeSkill(t, filepath.Join(userRoot, "r-tool"), `{"id":"r-tool","version":"0.2.0","prompt":"SKILL.md"}`, "# R tool\n\nuse it")

	// Builtin root: lower priority, must be overridden only by ID conflicts.
	writeSkill(t, filepath.Join(builtinRoot, "builtin-thing"), `{"id":"builtin-thing"}`, "# builtin\n")

	// Global lock: brave-search installed from a GitHub repo with a folder hash.
	globalLock := filepath.Join(home, ".agents", ".skill-lock.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(globalLock), 0o755))
	require.NoError(t, os.WriteFile(globalLock, []byte(`{
	  "version": 3,
	  "skills": {
	    "brave-search": {
	      "source": "badlogic/pi-skills",
	      "sourceType": "github",
	      "sourceUrl": "https://github.com/badlogic/pi-skills.git",
	      "skillPath": "brave-search/SKILL.md",
	      "skillFolderHash": "079a8cb038b9166f6570a1db1f8b576efbb30b24"
	    }
	  }
	}`), 0o644))

	svc := &Service{UserRoot: userRoot, BuiltinRoot: builtinRoot, HomeDir: home}
	result, err := svc.List("")
	require.NoError(t, err)
	require.Len(t, result.Skills, 3)

	var brave *AnnotatedSkill
	for i := range result.Skills {
		if result.Skills[i].SkillID == "brave-search" {
			brave = &result.Skills[i]
		}
	}
	require.NotNil(t, brave)
	require.NotNil(t, brave.Install)
	assert.Equal(t, "global", brave.Install.Scope)
	assert.Equal(t, "badlogic/pi-skills", brave.Install.Source)
	assert.Equal(t, "badlogic/pi-skills@brave-search", brave.Install.Package)
	assert.True(t, brave.Install.CanCheckForUpdates)
	assert.Equal(t, "https://skills.sh/badlogic/pi-skills/brave-search", brave.Install.SkillsShURL)
	assert.Equal(t, "079a8cb038b9166f6570a1db1f8b576efbb30b24", brave.Install.VersionHash)
}

func TestListProjectLockAnnotation(t *testing.T) {
	home := t.TempDir()
	userRoot := filepath.Join(home, ".pi", "agent", "skills")
	projectRoot := filepath.Join(home, "proj", ".ennote", "skills")
	workspace := filepath.Join(home, "proj")

	writeSkill(t, filepath.Join(projectRoot, "local-skill"), "",
		"---\nname: local-skill\n---\n\nbody\n")
	projectLock := filepath.Join(workspace, "skills-lock.json")
	require.NoError(t, os.WriteFile(projectLock, []byte(`{
	  "skills": {
	    "local-skill": {
	      "source": "acme/skills",
	      "sourceType": "github",
	      "skillPath": "local-skill/SKILL.md",
	      "computedHash": "abc123"
	    }
	  }
	}`), 0o644))

	svc := &Service{UserRoot: userRoot, HomeDir: home}
	result, err := svc.List(workspace)
	require.NoError(t, err)
	require.Len(t, result.Skills, 1)
	install := result.Skills[0].Install
	require.NotNil(t, install)
	assert.Equal(t, "project", install.Scope)
	assert.Equal(t, "abc123", install.VersionHash)
	// Project installs with a ref are not checkable; no ref means checkable.
	assert.True(t, install.CanCheckForUpdates)
}

func TestListSkipsNonSkillDirsAndReportsDiagnostics(t *testing.T) {
	home := t.TempDir()
	userRoot := filepath.Join(home, ".pi", "agent", "skills")
	require.NoError(t, os.MkdirAll(filepath.Join(userRoot, "random"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(userRoot, "random", "notes.txt"), []byte("hi"), 0o644))

	svc := &Service{UserRoot: userRoot, HomeDir: home}
	result, err := svc.List("")
	require.NoError(t, err)
	assert.Empty(t, result.Skills)
}

func TestToggleDisableModelInvocation(t *testing.T) {
	home := t.TempDir()
	userRoot := filepath.Join(home, "skills")
	dir := writeSkill(t, filepath.Join(userRoot, "web"), "",
		"---\nname: web\nallowed-tools: Bash(curl)\n---\n\n# Web\n\nbody\n")

	svc := &Service{UserRoot: userRoot, HomeDir: home}

	disabled, err := svc.ToggleDisabled(dir, true)
	require.NoError(t, err)
	assert.True(t, disabled)

	data, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	require.NoError(t, err)
	text := string(data)
	assert.Contains(t, text, "disable-model-invocation: true")
	assert.Contains(t, text, "allowed-tools: Bash(curl)")
	assert.NotContains(t, text, "disable-model-invocation: true\n---\n")

	// Re-toggle off removes only that key, preserving the rest.
	disabled, err = svc.ToggleDisabled(dir, false)
	require.NoError(t, err)
	assert.False(t, disabled)
	data, err = os.ReadFile(filepath.Join(dir, "SKILL.md"))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "disable-model-invocation")
	assert.Contains(t, string(data), "allowed-tools: Bash(curl)")
	assert.Contains(t, string(data), "# Web")

	// No frontmatter: toggle wraps the doc in a new frontmatter block.
	plain := writeSkill(t, filepath.Join(userRoot, "plain"), "", "# Plain\n\nbody\n")
	disabled, err = svc.ToggleDisabled(plain, true)
	require.NoError(t, err)
	assert.True(t, disabled)
	data, err = os.ReadFile(filepath.Join(plain, "SKILL.md"))
	require.NoError(t, err)
	assert.True(t, frontmatterKeyTrue(string(data), "disable-model-invocation"))
	assert.Contains(t, string(data), "# Plain")
}

func TestLockHelpers(t *testing.T) {
	entries := map[string]skillLockEntry{
		"PDF": {Source: "openai/skills", SourceType: "github"},
	}
	// Case-insensitive lookup.
	entry, ok := findLockEntry(entries, "pdf")
	assert.True(t, ok)
	assert.Equal(t, "openai/skills", entry.Source)

	assert.Equal(t, "badlogic/pi-skills", normalizeSource("https://github.com/badlogic/pi-skills.git", "github"))
	assert.Equal(t, "tavily-ai/skills", normalizeSource("tavily-ai/skills", "github"))
	assert.Equal(t, "", buildSkillsShURL("", "x"))
	assert.Equal(t, "https://skills.sh/org/repo/skill%20name", buildSkillsShURL("org/repo", "skill name"))
	assert.True(t, isWithin("/a/b/skills/x", "/a/b/skills"))
	assert.False(t, isWithin("/a/b/other/x", "/a/b/skills"))
}

func TestAnnotatedSkillJSONShape(t *testing.T) {
	home := t.TempDir()
	userRoot := filepath.Join(home, "skills")
	writeSkill(t, filepath.Join(userRoot, "web"), `{"id":"web"}`, "---\nname: web\n---\n\nbody\n")
	svc := &Service{UserRoot: userRoot, HomeDir: home}
	result, err := svc.List("")
	require.NoError(t, err)
	data, err := json.Marshal(result)
	require.NoError(t, err)
	// Frontend-visible keys survive serialization.
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(data, &decoded))
	skills, ok := decoded["skills"].([]any)
	require.True(t, ok)
	require.Len(t, skills, 1)
	first, ok := skills[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "web", first["skillId"])
	assert.Equal(t, "web", first["name"])
}

func TestListMergesMultipleRootsWithPriority(t *testing.T) {
	home := t.TempDir()
	userRoot := filepath.Join(home, "skills") // ennote default
	piRoot := filepath.Join(home, ".pi", "agent", "skills")
	claudeRoot := filepath.Join(home, ".claude", "skills")

	// Same skill id in default (pri 0) and claude (pri 20): default wins.
	writeSkill(t, filepath.Join(userRoot, "shared"), `{"id":"shared","version":"0.1.0"}`, "# default\n")
	writeSkill(t, filepath.Join(claudeRoot, "shared"), "", "---\nname: shared\n---\n\n# claude version\n")
	// Only in claude (pri 20) and only in pi (pri 10).
	writeSkill(t, filepath.Join(claudeRoot, "claude-only"), "", "---\nname: claude-only\n---\n\n# c\n")
	writeSkill(t, filepath.Join(piRoot, "pi-only"), "", "---\nname: pi-only\n---\n\n# p\n")

	svc := &Service{
		UserRoot: userRoot, BuiltinRoot: "", HomeDir: home,
		AdditionalRoots: []Root{
			{Name: "pi", Path: piRoot, Priority: 10},
			{Name: "claude", Path: claudeRoot, Priority: 20},
		},
	}
	result, err := svc.List("")
	require.NoError(t, err)
	require.Len(t, result.Skills, 3)

	byID := map[string]AnnotatedSkill{}
	for _, skill := range result.Skills {
		byID[skill.SkillID] = skill
	}
	// Default root wins the conflict.
	assert.Contains(t, byID["shared"].BaseDir, "skills/shared")
	assert.NotContains(t, byID["shared"].BaseDir, ".claude")
	assert.Contains(t, byID["claude-only"].BaseDir, ".claude")
	assert.Contains(t, byID["pi-only"].BaseDir, ".pi")

	// ResolveDir mirrors the winning root.
	dir, ok := svc.ResolveDir("shared")
	require.True(t, ok)
	assert.Contains(t, dir, "skills/shared")
	dir, ok = svc.ResolveDir("pi-only")
	require.True(t, ok)
	assert.Contains(t, dir, ".pi")
	_, ok = svc.ResolveDir("missing")
	assert.False(t, ok)
}

func TestResolveDirRejectsTraversal(t *testing.T) {
	home := t.TempDir()
	svc := &Service{UserRoot: filepath.Join(home, "skills"), HomeDir: home}
	for _, rel := range []string{"..", "../x", "/etc", "a/../../b", ""} {
		_, ok := svc.ResolveDir(rel)
		assert.False(t, ok, rel)
	}
}

// stubNpxSuccess makes the CLI wrapper report success without running npx; the
// relocation under test is the Worker's own move, not the CLI's write.
func stubNpxSuccess(t *testing.T) {
	t.Helper()
	runNpx = func(_ context.Context, _ []string, _ time.Duration, _ string, _ []string) (string, error) {
		return "Installation complete", nil
	}
	t.Cleanup(func() { runNpx = realRunNpx })
}

func TestInstallRelocatesProjectSkillsIntoEnnoteNamespace(t *testing.T) {
	stubNpxSuccess(t)
	home := t.TempDir()
	workspace := filepath.Join(home, "proj")
	writeSkill(t, filepath.Join(workspace, ".pi", "skills", "web"), "",
		"---\nname: web\ndescription: Web.\n---\n\nbody\n")

	svc := &Service{UserRoot: filepath.Join(home, "skills"), HomeDir: home}
	_, err := svc.Install(context.Background(), "acme/skills@web", "project", workspace)
	require.NoError(t, err)

	_, err = os.Stat(filepath.Join(workspace, ".ennote", "skills", "web", "SKILL.md"))
	require.NoError(t, err, "install must land in .ennote/skills")
	_, err = os.Stat(filepath.Join(workspace, ".pi"))
	assert.True(t, os.IsNotExist(err), "the empty .pi directory must be cleaned up")

	// The management list reads the new project root.
	result, err := svc.List(workspace)
	require.NoError(t, err)
	require.Len(t, result.Skills, 1)
	assert.Equal(t, "project", result.Skills[0].SourceInfo.Scope)
}

func TestInstallRelocatesGlobalSkillsIntoUserRoot(t *testing.T) {
	stubNpxSuccess(t)
	home := t.TempDir()
	userRoot := filepath.Join(home, "skills")
	writeSkill(t, filepath.Join(home, ".pi", "agent", "skills", "web"), "",
		"---\nname: web\ndescription: Web.\n---\n\nbody\n")

	svc := &Service{UserRoot: userRoot, HomeDir: home}
	_, err := svc.Install(context.Background(), "acme/skills@web", "global", "")
	require.NoError(t, err)

	_, err = os.Stat(filepath.Join(userRoot, "web", "SKILL.md"))
	require.NoError(t, err, "global install must land in UserRoot")
	_, err = os.Stat(filepath.Join(home, ".pi"))
	assert.True(t, os.IsNotExist(err), "the empty .pi chain must be cleaned up")
}

func TestInstallRelocationOverwritesPreviousVersion(t *testing.T) {
	stubNpxSuccess(t)
	home := t.TempDir()
	workspace := filepath.Join(home, "proj")
	writeSkill(t, filepath.Join(workspace, ".ennote", "skills", "web"), "",
		"---\nname: web\n---\n\nold body\n")
	writeSkill(t, filepath.Join(workspace, ".pi", "skills", "web"), "",
		"---\nname: web\n---\n\nnew body\n")

	svc := &Service{UserRoot: filepath.Join(home, "skills"), HomeDir: home}
	_, err := svc.Install(context.Background(), "acme/skills@web", "project", workspace)
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(workspace, ".ennote", "skills", "web", "SKILL.md"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "new body")
}

func TestRemoveGlobalRequiresLockEntry(t *testing.T) {
	home := t.TempDir()
	userRoot := filepath.Join(home, "skills")
	authored := writeSkill(t, filepath.Join(userRoot, "authored"), "",
		"---\nname: authored\n---\n\nbody\n")
	market := writeSkill(t, filepath.Join(userRoot, "market"), "",
		"---\nname: market\n---\n\nbody\n")
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".agents", ".skill-lock.json"),
		[]byte(`{"skills":{"market":{"source":"acme/skills","sourceType":"github"}}}`), 0o644))

	svc := &Service{UserRoot: userRoot, HomeDir: home}
	err := svc.RemoveGlobal(authored)
	assert.ErrorContains(t, err, "not marketplace-installed")
	_, err = os.Stat(authored)
	require.NoError(t, err, "a user-authored skill must survive")

	require.NoError(t, svc.RemoveGlobal(market))
	_, err = os.Stat(market)
	assert.True(t, os.IsNotExist(err))

	err = svc.RemoveGlobal(filepath.Join(home, "elsewhere", "skill"))
	assert.ErrorContains(t, err, "not in the managed global skills root")
}
