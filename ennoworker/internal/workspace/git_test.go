package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsGitRepo(t *testing.T) {
	plain := t.TempDir()
	assert.False(t, IsGitRepo(plain), "plain dir is not a git repo")

	repo := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(repo, ".git"), 0o755))
	assert.True(t, IsGitRepo(repo), ".git dir is a git repo")

	wt := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /x/.git/worktrees/wt\n"), 0o644))
	assert.True(t, IsGitRepo(wt), ".git file (linked worktree) is a git repo")
}

func TestCommonGitDirCanonicalRepo(t *testing.T) {
	repo := t.TempDir()
	gitDir := filepath.Join(repo, ".git")
	require.NoError(t, os.Mkdir(gitDir, 0o755))
	got, err := CommonGitDir(repo)
	require.NoError(t, err)
	assert.Equal(t, gitDir, got)
}

func TestCommonGitDirLinkedWorktree(t *testing.T) {
	// Build the linked-worktree layout by hand (no git binary needed):
	//   canonical/.git/worktrees/wt/commondir -> "../.."
	//   worktree/.git -> "gitdir: <canonical>/.git/worktrees/wt"
	root := t.TempDir()
	canonical := filepath.Join(root, "canonical")
	common := filepath.Join(canonical, ".git")
	admin := filepath.Join(common, "worktrees", "wt")
	require.NoError(t, os.MkdirAll(admin, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(admin, "commondir"), []byte("../..\n"), 0o644))

	wt := filepath.Join(root, "wt")
	require.NoError(t, os.MkdirAll(wt, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+admin+"\n"), 0o644))

	got, err := CommonGitDir(wt)
	require.NoError(t, err)
	assert.Equal(t, common, got, "commondir resolves back to the shared git directory")
}

func TestCommonGitDirNonGit(t *testing.T) {
	_, err := CommonGitDir(t.TempDir())
	require.Error(t, err)
}

func TestCommonGitDirMalformedWorktreeFile(t *testing.T) {
	wt := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("not-a-gitdir-line\n"), 0o644))
	_, err := CommonGitDir(wt)
	require.Error(t, err)
}
