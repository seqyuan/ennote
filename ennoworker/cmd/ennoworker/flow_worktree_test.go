package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func initGitProject(t *testing.T, gitRepo bool) (*sessionstore.Manager, *projectstore.Store, *domain.Session, string) {
	t.Helper()
	if gitRepo {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git not installed")
		}
	}
	ctx := context.Background()
	projects := &projectstore.Store{Root: t.TempDir()}
	hostRoot := t.TempDir()
	if gitRepo {
		run := func(args ...string) {
			t.Helper()
			full := append([]string{"-C", hostRoot}, args...)
			out, err := exec.Command("git", full...).CombinedOutput()
			require.NoError(t, err, string(out))
		}
		run("init", "-q", "-b", "main")
		require.NoError(t, os.WriteFile(filepath.Join(hostRoot, "base.txt"), []byte("base\n"), 0o644))
		run("add", "base.txt")
		run("-c", "user.name=iso", "-c", "user.email=iso@local", "-c", "commit.gpgsign=false", "commit", "-qm", "base")
	}
	project, _, err := projects.CreateWithWorkspace(ctx, domain.CreateProjectInput{Name: "iso", HostPath: hostRoot})
	require.NoError(t, err)
	sessions := sessionstore.NewManager(projects.Root, projects)
	t.Cleanup(func() { require.NoError(t, sessions.Close()) })
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: project.ID, Title: "flow"})
	require.NoError(t, err)
	return sessions, projects, session, hostRoot
}

func TestFlowWorktreeProvisionerGitWorkspace(t *testing.T) {
	sessions, projects, session, canonical := initGitProject(t, true)
	ctx := context.Background()
	homeDir := t.TempDir()
	provision := flowWorktreeProvisioner(sessions, projects, homeDir, "bwrap")
	node := &domain.RunAgentFlowNode{Handle: "producer"}

	wt, err := provision(ctx, session.ID, "flow-run-1", node)
	require.NoError(t, err)
	require.NotNil(t, wt)
	assert.Equal(t, filepath.Join(homeDir, "runtime", "worktrees", "flow-run-1", "producer"), wt.Root)
	assert.Equal(t, "ennote/flow-run-1/producer/task", wt.Branch)
	base, err := workspace.HeadCommit(canonical)
	require.NoError(t, err)
	assert.Equal(t, base, wt.BaseCommit)
	assert.True(t, workspace.IsGitRepo(wt.Root))

	// The sandbox's .ennote tmpfs mountpoint must stay out of git status.
	mount, err := workspace.WorktreeMountFor(wt.Root, wt.Branch)
	require.NoError(t, err)
	exclude, err := os.ReadFile(filepath.Join(mount.AdminDir, "info", "exclude"))
	require.NoError(t, err)
	assert.Contains(t, string(exclude), ".ennote/")

	// Re-dispatch (infra hold / retry) reuses the surviving worktree unchanged.
	node.Worktree = wt
	again, err := provision(ctx, session.ID, "flow-run-1", node)
	require.NoError(t, err)
	assert.Equal(t, wt, again)

	// A crashed attempt whose directory is gone reconciles and re-provisions.
	require.NoError(t, os.RemoveAll(wt.Root))
	rebuilt, err := provision(ctx, session.ID, "flow-run-1", node)
	require.NoError(t, err)
	require.NotNil(t, rebuilt)
	assert.Equal(t, wt.Root, rebuilt.Root)
	assert.Equal(t, wt.Branch, rebuilt.Branch)
	assert.True(t, workspace.IsGitRepo(rebuilt.Root))
}

func TestFlowWorktreeProvisionerFallbacks(t *testing.T) {
	ctx := context.Background()

	// Degraded sandbox cannot narrow the git binds: fall back to canonical.
	sessions, projects, session, _ := initGitProject(t, true)
	provision := flowWorktreeProvisioner(sessions, projects, t.TempDir(), "none")
	wt, err := provision(ctx, session.ID, "flow-run-1", &domain.RunAgentFlowNode{Handle: "producer"})
	require.NoError(t, err)
	assert.Nil(t, wt)

	// A non-git workspace has no worktree to give: same documented fallback.
	plainSessions, plainProjects, plainSession, _ := initGitProject(t, false)
	provision = flowWorktreeProvisioner(plainSessions, plainProjects, t.TempDir(), "bwrap")
	wt, err = provision(ctx, plainSession.ID, "flow-run-1", &domain.RunAgentFlowNode{Handle: "producer"})
	require.NoError(t, err)
	assert.Nil(t, wt)
}

func TestFlowWorktreeProvisionerRejectsUnsafeHandle(t *testing.T) {
	sessions, projects, session, _ := initGitProject(t, true)
	provision := flowWorktreeProvisioner(sessions, projects, t.TempDir(), "bwrap")
	for _, handle := range []string{"../escape", "a/../../b", "a b"} {
		wt, err := provision(context.Background(), session.ID, "flow-run-1", &domain.RunAgentFlowNode{Handle: handle})
		require.Error(t, err, handle)
		assert.Nil(t, wt, handle)
		assert.True(t, strings.Contains(err.Error(), "branch") || strings.Contains(err.Error(), "ref"), handle)
	}
}