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

// The acceptance/check workspace lookup must fail closed on the same
// worktree+sandbox combination the executor rejects (delegation_execute.go):
// a SandboxNone runtime cannot narrow the shared gitdir binds, so honoring a
// worktree assignment there would silently run against an unisolated root.
func TestFlowWorkspaceManagerRejectsWorktreeWithoutBwrap(t *testing.T) {
	sessions, projects, session, _ := initGitProject(t, true)
	ctx := context.Background()
	homeDir := t.TempDir()
	provision := flowWorktreeProvisioner(sessions, projects, homeDir, "bwrap")
	wt, err := provision(ctx, session.ID, "flow-run-1", &domain.RunAgentFlowNode{Handle: "producer"})
	require.NoError(t, err)
	require.NotNil(t, wt)

	_, err = flowWorkspaceManager(ctx, sessions, projects, homeDir, "none", "acceptance", session.ID, wt)
	require.Error(t, err, "SandboxNone cannot honor a worktree assignment")

	manager, err := flowWorkspaceManager(ctx, sessions, projects, homeDir, "bwrap", "acceptance", session.ID, wt)
	require.NoError(t, err)
	assert.Equal(t, wt.Root, manager.Jail.Root(), "the execution root is the worktree")
	require.NotNil(t, manager.Worktree, "the narrowed git binds are set")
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

func commitInFlowWorktree(t *testing.T, wt *domain.FlowWorktree, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(wt.Root, name), []byte(content), 0o644))
	run := func(args ...string) {
		t.Helper()
		full := append([]string{"-C", wt.Root}, args...)
		out, err := exec.Command("git", full...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	run("add", name)
	run("-c", "user.name=iso", "-c", "user.email=iso@local", "-c", "commit.gpgsign=false", "commit", "-qm", "task "+name)
}

// Settlement merges the writer's branch into canonical HEAD and removes the
// worktree directory; the merged branch survives until reconciliation deletes
// it, so a crash between merge and checkpoint replays as a no-op merge.
func TestFlowWorktreeSettlerMergesAndRemoves(t *testing.T) {
	sessions, projects, session, canonical := initGitProject(t, true)
	ctx := context.Background()
	provision := flowWorktreeProvisioner(sessions, projects, t.TempDir(), "bwrap")
	settle := flowWorktreeSettler(sessions, projects)
	reconcile := flowWorktreeReconciler(sessions, projects)

	wt, err := provision(ctx, session.ID, "flow-run-1", &domain.RunAgentFlowNode{Handle: "producer"})
	require.NoError(t, err)
	commitInFlowWorktree(t, wt, "out.txt", "writer output\n")

	require.NoError(t, settle(ctx, session.ID, wt, true))
	data, err := os.ReadFile(filepath.Join(canonical, "out.txt"))
	require.NoError(t, err, "the merge must land the writer's file in canonical")
	assert.Equal(t, "writer output\n", string(data))
	_, err = os.Stat(wt.Root)
	assert.True(t, os.IsNotExist(err), "the worktree directory must be removed")
	exists, err := workspace.BranchExists(canonical, wt.Branch)
	require.NoError(t, err)
	assert.True(t, exists, "the merged branch stays for reconciliation to delete")

	// Crash replay: merge is idempotent and the gone directory is pruned, not
	// an error that would fail a task whose work already landed.
	require.NoError(t, settle(ctx, session.ID, wt, true))

	require.NoError(t, reconcile(ctx, session.ID, "flow-run-1", nil))
	exists, err = workspace.BranchExists(canonical, wt.Branch)
	require.NoError(t, err)
	assert.False(t, exists, "reconciliation deletes the unclaimed merged branch")
}

// A discard removes the worktree and branch WITHOUT merging: a failed task's
// work never lands in the user's history.
func TestFlowWorktreeSettlerDiscardsWithoutMerge(t *testing.T) {
	sessions, projects, session, canonical := initGitProject(t, true)
	ctx := context.Background()
	provision := flowWorktreeProvisioner(sessions, projects, t.TempDir(), "bwrap")
	settle := flowWorktreeSettler(sessions, projects)

	wt, err := provision(ctx, session.ID, "flow-run-1", &domain.RunAgentFlowNode{Handle: "producer"})
	require.NoError(t, err)
	commitInFlowWorktree(t, wt, "out.txt", "failed attempt\n")

	require.NoError(t, settle(ctx, session.ID, wt, false))
	_, err = os.Stat(filepath.Join(canonical, "out.txt"))
	assert.True(t, os.IsNotExist(err), "a discard must not land the file")
	_, err = os.Stat(wt.Root)
	assert.True(t, os.IsNotExist(err))
	exists, err := workspace.BranchExists(canonical, wt.Branch)
	require.NoError(t, err)
	assert.False(t, exists, "a discard deletes the unmerged branch")
}

// A merge conflict surfaces as an error so the orchestrator settles the node
// failed instead of claiming completion.
func TestFlowWorktreeSettlerMergeConflictErrors(t *testing.T) {
	sessions, projects, session, _ := initGitProject(t, true)
	ctx := context.Background()
	provision := flowWorktreeProvisioner(sessions, projects, t.TempDir(), "bwrap")
	settle := flowWorktreeSettler(sessions, projects)

	wtA, err := provision(ctx, session.ID, "flow-run-1", &domain.RunAgentFlowNode{Handle: "a"})
	require.NoError(t, err)
	wtB, err := provision(ctx, session.ID, "flow-run-1", &domain.RunAgentFlowNode{Handle: "b"})
	require.NoError(t, err)
	commitInFlowWorktree(t, wtA, "base.txt", "A line\n")
	commitInFlowWorktree(t, wtB, "base.txt", "B line\n")

	require.NoError(t, settle(ctx, session.ID, wtA, true))
	require.Error(t, settle(ctx, session.ID, wtB, true), "overlapping edits must surface the conflict")
}

// Reconciliation removes only the run's unclaimed worktrees and branches: a
// node fact keeps its worktree, another run's namespace is untouched, and a
// crash leftover (directory gone, branch alive) is still pruned.
func TestFlowWorktreeReconcilerPrunesOrphansOnly(t *testing.T) {
	sessions, projects, session, canonical := initGitProject(t, true)
	ctx := context.Background()
	provision := flowWorktreeProvisioner(sessions, projects, t.TempDir(), "bwrap")
	reconcile := flowWorktreeReconciler(sessions, projects)

	claimed, err := provision(ctx, session.ID, "flow-run-1", &domain.RunAgentFlowNode{Handle: "claimed"})
	require.NoError(t, err)
	orphan, err := provision(ctx, session.ID, "flow-run-1", &domain.RunAgentFlowNode{Handle: "orphan"})
	require.NoError(t, err)
	otherRun, err := provision(ctx, session.ID, "flow-run-2", &domain.RunAgentFlowNode{Handle: "other"})
	require.NoError(t, err)
	// Crash leftover: the directory is gone but the branch survives.
	crashed, err := provision(ctx, session.ID, "flow-run-1", &domain.RunAgentFlowNode{Handle: "crashed"})
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(crashed.Root))

	require.NoError(t, reconcile(ctx, session.ID, "flow-run-1", []string{claimed.Branch}))

	assert.True(t, workspace.IsGitRepo(claimed.Root), "a claimed worktree survives")
	_, err = os.Stat(orphan.Root)
	assert.True(t, os.IsNotExist(err), "an unclaimed worktree is removed")
	exists, err := workspace.BranchExists(canonical, orphan.Branch)
	require.NoError(t, err)
	assert.False(t, exists)
	exists, err = workspace.BranchExists(canonical, crashed.Branch)
	require.NoError(t, err)
	assert.False(t, exists, "a crash leftover branch is pruned")
	assert.True(t, workspace.IsGitRepo(otherRun.Root), "another run's namespace is untouched")
	exists, err = workspace.BranchExists(canonical, claimed.Branch)
	require.NoError(t, err)
	assert.True(t, exists)
}
