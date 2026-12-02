package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRunStates is the collector's database stand-in: the interesting behaviour
// is in the git gates, not in how a run row is stored.
type fakeRunStates struct {
	stale map[string]domain.FlowState
	owned map[string]string
	err   error
}

func (f fakeRunStates) RunStates(context.Context) (map[string]string, map[string]domain.FlowState, error) {
	if f.err != nil {
		return nil, nil, f.err
	}
	return f.owned, f.stale, nil
}

type gcFixture struct {
	sessions  *sessionstore.Manager
	projects  *projectstore.Store
	sessionID string
	canonical string
	homeDir   string
	provision func(context.Context, string, string, *domain.RunAgentFlowNode) (*domain.FlowWorktree, error)
}

func newGCFixture(t *testing.T) *gcFixture {
	t.Helper()
	sessions, projects, session, canonical := initGitProject(t, true)
	homeDir := t.TempDir()
	return &gcFixture{
		sessions: sessions, projects: projects, sessionID: session.ID,
		canonical: canonical, homeDir: homeDir,
		provision: flowWorktreeProvisioner(sessions, projects, homeDir, "bwrap"),
	}
}

func (f *gcFixture) provisionRun(t *testing.T, runID, handle string) *domain.FlowWorktree {
	t.Helper()
	wt, err := f.provision(context.Background(), f.sessionID, runID, &domain.RunAgentFlowNode{Handle: handle})
	require.NoError(t, err)
	require.NotNil(t, wt)
	return wt
}

func (f *gcFixture) collect(t *testing.T, runs runStateProvider, now time.Time, grace time.Duration) worktreeGCResult {
	t.Helper()
	result, err := gcStaleWorktrees(context.Background(), runs, f.sessions, f.projects, f.homeDir, now, grace)
	require.NoError(t, err)
	return result
}

// A terminal run's worktree whose branch already merged into canonical HEAD is
// collected: the work is in the user's history, so nothing is lost.
func (f *gcFixture) assertCollected(t *testing.T, wt *domain.FlowWorktree, result worktreeGCResult) {
	t.Helper()
	_, statErr := os.Stat(wt.Root)
	assert.True(t, os.IsNotExist(statErr), "the worktree directory must be removed")
	exists, err := workspace.BranchExists(f.canonical, wt.Branch)
	require.NoError(t, err)
	assert.False(t, exists, "the merged branch must be deleted")
	assert.GreaterOrEqual(t, result.Removed, 1)
	assert.GreaterOrEqual(t, result.Branches, 1)
}

// The run directory itself is removed once it is empty.
func (f *gcFixture) assertRunDirRemoved(t *testing.T, runID string) {
	t.Helper()
	_, err := os.Stat(filepath.Join(f.homeDir, "runtime", "worktrees", runID))
	assert.True(t, os.IsNotExist(err), "an emptied run directory must be removed")
}

func TestGCStaleWorktreesRemovesMergedTerminalRun(t *testing.T) {
	f := newGCFixture(t)
	wt := f.provisionRun(t, "run-done", "producer")
	commitInFlowWorktree(t, wt, "out.txt", "merged output\n")
	require.NoError(t, flowWorktreeSettler(f.sessions, f.projects)(context.Background(), f.sessionID, wt, true))
	// Simulate the crash window: the merge landed but the worktree and branch
	// survived (settle is replayed here by re-provisioning the same branch).
	rebuilt := f.provisionRun(t, "run-done", "producer")

	runs := fakeRunStates{
		stale: map[string]domain.FlowState{"run-done": domain.FlowStateCompleted},
		owned: map[string]string{"run-done": f.sessionID},
	}
	result := f.collect(t, runs, time.Now(), staleWorktreeGrace)
	f.assertCollected(t, rebuilt, result)
	f.assertRunDirRemoved(t, "run-done")
}

// A live run is never touched, whatever its worktree looks like.
func TestGCStaleWorktreesKeepsActiveRun(t *testing.T) {
	f := newGCFixture(t)
	wt := f.provisionRun(t, "run-live", "producer")
	runs := fakeRunStates{
		stale: map[string]domain.FlowState{"run-live": domain.FlowStateRunning},
		owned: map[string]string{"run-live": f.sessionID},
	}
	f.collect(t, runs, time.Now(), staleWorktreeGrace)
	assert.True(t, workspace.IsGitRepo(wt.Root), "an active run's worktree must survive")
	exists, err := workspace.BranchExists(f.canonical, wt.Branch)
	require.NoError(t, err)
	assert.True(t, exists)
}

// Uncommitted work may be the only evidence of a failed task: a dirty worktree
// survives even when its run is terminal.
func TestGCStaleWorktreesKeepsDirtyWorktree(t *testing.T) {
	f := newGCFixture(t)
	wt := f.provisionRun(t, "run-failed", "producer")
	require.NoError(t, os.WriteFile(filepath.Join(wt.Root, "half-done.txt"), []byte("wip\n"), 0o644))

	runs := fakeRunStates{
		stale: map[string]domain.FlowState{"run-failed": domain.FlowStateFailed},
		owned: map[string]string{"run-failed": f.sessionID},
	}
	result := f.collect(t, runs, time.Now(), staleWorktreeGrace)
	assert.True(t, workspace.IsGitRepo(wt.Root), "a dirty worktree is evidence and must survive")
	assert.GreaterOrEqual(t, result.Kept, 1)
}

// A dirty worktree on a MERGED branch is kept, and its branch is not even
// attempted: git refuses to delete a checked-out branch, which would otherwise
// report a failure on every startup for a deliberately retained worktree.
func TestGCStaleWorktreesKeepsCheckedOutBranchOfDirtyWorktree(t *testing.T) {
	f := newGCFixture(t)
	wt := f.provisionRun(t, "run-dirty-merged", "producer")
	commitInFlowWorktree(t, wt, "out.txt", "merged\n")
	require.NoError(t, workspace.MergeBack(f.canonical, wt.Branch))
	// Uncommitted edit after the merge: the directory must survive as evidence.
	require.NoError(t, os.WriteFile(filepath.Join(wt.Root, "wip.txt"), []byte("wip\n"), 0o600))

	runs := fakeRunStates{
		stale: map[string]domain.FlowState{"run-dirty-merged": domain.FlowStateCompleted},
		owned: map[string]string{"run-dirty-merged": f.sessionID},
	}
	result := f.collect(t, runs, time.Now(), staleWorktreeGrace)
	assert.True(t, workspace.IsGitRepo(wt.Root), "a dirty worktree survives")
	exists, err := workspace.BranchExists(f.canonical, wt.Branch)
	require.NoError(t, err)
	assert.True(t, exists, "the checked-out branch must survive with its worktree")
	assert.Zero(t, result.Failed, "a refused delete must not be reported as a collection failure")
}

// A committed but never merged branch is user-visible work the canonical history
// does not contain: a background pass must not discard it.
func TestGCStaleWorktreesKeepsUnmergedBranch(t *testing.T) {
	f := newGCFixture(t)
	wt := f.provisionRun(t, "run-unmerged", "producer")
	commitInFlowWorktree(t, wt, "out.txt", "never merged\n")

	runs := fakeRunStates{
		stale: map[string]domain.FlowState{"run-unmerged": domain.FlowStateCancelled},
		owned: map[string]string{"run-unmerged": f.sessionID},
	}
	result := f.collect(t, runs, time.Now(), staleWorktreeGrace)
	assert.True(t, workspace.IsGitRepo(wt.Root), "unmerged work must survive")
	exists, err := workspace.BranchExists(f.canonical, wt.Branch)
	require.NoError(t, err)
	assert.True(t, exists, "the unmerged branch must survive")
	assert.GreaterOrEqual(t, result.Kept, 1)
}

// A run the Worker has no record of is only collected after the grace window,
// and only when nothing is left that needs a merge check.
func TestGCStaleWorktreesHonoursGraceForUnknownRuns(t *testing.T) {
	f := newGCFixture(t)
	wt := f.provisionRun(t, "run-unknown", "producer")
	runs := fakeRunStates{}

	// Fresh: inside the grace window, nothing is touched.
	f.collect(t, runs, time.Now(), staleWorktreeGrace)
	exists, err := workspace.BranchExists(f.canonical, wt.Branch)
	require.NoError(t, err)
	assert.True(t, exists)

	// A surviving git worktree of an unknown run still survives the grace
	// window: without the run there is no canonical repository to justify it.
	f.collect(t, runs, time.Now().Add(2*staleWorktreeGrace), staleWorktreeGrace)
	assert.True(t, workspace.IsGitRepo(wt.Root), "an unknown run's git worktree stays for inspection")
}

// A half-created directory of an unknown run is collected after the grace
// window: it holds no git state to protect.
func TestGCStaleWorktreesRemovesGracefulPlainDir(t *testing.T) {
	f := newGCFixture(t)
	runDir := filepath.Join(f.homeDir, "runtime", "worktrees", "run-partial")
	require.NoError(t, os.MkdirAll(filepath.Join(runDir, "producer"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(runDir, "producer", "scratch.txt"), []byte("x\n"), 0o644))

	runs := fakeRunStates{}
	f.collect(t, runs, time.Now(), staleWorktreeGrace)
	_, err := os.Stat(runDir)
	require.NoError(t, err, "inside the grace window it must survive")

	result := f.collect(t, runs, time.Now().Add(2*staleWorktreeGrace), staleWorktreeGrace)
	_, err = os.Stat(runDir)
	assert.True(t, os.IsNotExist(err), "past the grace window a plain directory is collected")
	assert.GreaterOrEqual(t, result.Removed, 1)
}

// Liveness is a precondition for deleting anything: a provider that cannot read
// every Session aborts the pass instead of treating their runs as unknown.
func TestGCStaleWorktreesAbortsWhenRunStatesUnreadable(t *testing.T) {
	f := newGCFixture(t)
	wt := f.provisionRun(t, "run-done", "producer")
	commitInFlowWorktree(t, wt, "out.txt", "merged\n")
	require.NoError(t, flowWorktreeSettler(f.sessions, f.projects)(context.Background(), f.sessionID, wt, true))
	rebuilt := f.provisionRun(t, "run-done", "producer")

	_, err := gcStaleWorktrees(context.Background(),
		fakeRunStates{err: assert.AnError}, f.sessions, f.projects, f.homeDir,
		time.Now().Add(2*staleWorktreeGrace), staleWorktreeGrace)
	require.Error(t, err)
	assert.True(t, workspace.IsGitRepo(rebuilt.Root), "no deletion may follow partial liveness knowledge")
}

// Another run's namespace is untouched by a collection pass.
func TestGCStaleWorktreesLeavesOtherRunsAlone(t *testing.T) {
	f := newGCFixture(t)
	done := f.provisionRun(t, "run-done", "producer")
	other := f.provisionRun(t, "run-live", "producer")
	commitInFlowWorktree(t, done, "out.txt", "merged\n")
	require.NoError(t, workspace.MergeBack(f.canonical, done.Branch))

	runs := fakeRunStates{
		stale: map[string]domain.FlowState{
			"run-done": domain.FlowStateCompleted,
			"run-live": domain.FlowStateRunning,
		},
		owned: map[string]string{"run-done": f.sessionID, "run-live": f.sessionID},
	}
	f.collect(t, runs, time.Now(), staleWorktreeGrace)
	assert.True(t, workspace.IsGitRepo(other.Root), "a running run's worktree survives")
}

// Startup wiring must not be blocked by a home with no worktree root at all.
func TestGCStaleWorktreesNoRootIsANoop(t *testing.T) {
	f := newGCFixture(t)
	result, err := gcStaleWorktrees(context.Background(), fakeRunStates{}, f.sessions, f.projects,
		f.homeDir, time.Now(), staleWorktreeGrace)
	require.NoError(t, err)
	assert.Equal(t, worktreeGCResult{}, result)
}

// A run whose canonical workspace cannot be resolved (its Session or project
// record is gone) must be kept: without the repository neither the clean nor the
// merged gate can be evaluated.
func TestGCStaleWorktreesKeepsRunWithUnresolvableCanonical(t *testing.T) {
	f := newGCFixture(t)
	wt := f.provisionRun(t, "run-orphaned", "producer")
	commitInFlowWorktree(t, wt, "out.txt", "merged\n")
	require.NoError(t, workspace.MergeBack(f.canonical, wt.Branch))

	runs := fakeRunStates{
		stale: map[string]domain.FlowState{"run-orphaned": domain.FlowStateCompleted},
		// A completed run whose owning Session no longer resolves.
		owned: map[string]string{"run-orphaned": "00000000-0000-4000-8000-000000000000"},
	}
	result := f.collect(t, runs, time.Now(), staleWorktreeGrace)
	assert.True(t, workspace.IsGitRepo(wt.Root), "an unresolvable run's worktree must survive")
	assert.GreaterOrEqual(t, result.Kept, 1)
}

// A half-created (non-git) child directory of a terminal run is collected once
// empty; one with content stays as evidence.
func TestGCStaleWorktreesRemovesEmptyHalfCreatedDir(t *testing.T) {
	f := newGCFixture(t)
	runDir := filepath.Join(f.homeDir, "runtime", "worktrees", "run-half")
	empty := filepath.Join(runDir, "empty")
	filled := filepath.Join(runDir, "filled")
	require.NoError(t, os.MkdirAll(empty, 0o700))
	require.NoError(t, os.MkdirAll(filled, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(filled, "note.txt"), []byte("evidence\n"), 0o600))

	runs := fakeRunStates{
		stale: map[string]domain.FlowState{"run-half": domain.FlowStateFailed},
		owned: map[string]string{"run-half": f.sessionID},
	}
	f.collect(t, runs, time.Now(), staleWorktreeGrace)

	_, err := os.Stat(empty)
	assert.True(t, os.IsNotExist(err), "an empty half-created directory is collected")
	_, err = os.Stat(filepath.Join(filled, "note.txt"))
	require.NoError(t, err, "a half-created directory with content stays as evidence")
}

// Defense in depth: a clean worktree whose checkout sits on a branch outside the
// run namespace is kept, because the merge gate proved nothing about it.
func TestGCStaleWorktreesKeepsWorktreeOnForeignBranch(t *testing.T) {
	f := newGCFixture(t)
	wt := f.provisionRun(t, "run-foreign", "producer")
	run := func(args ...string) {
		t.Helper()
		full := append([]string{"-C", wt.Root}, args...)
		out, err := exec.Command("git", full...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	run("checkout", "-q", "-b", "elsewhere/task")

	runs := fakeRunStates{
		stale: map[string]domain.FlowState{"run-foreign": domain.FlowStateCompleted},
		owned: map[string]string{"run-foreign": f.sessionID},
	}
	f.collect(t, runs, time.Now(), staleWorktreeGrace)
	assert.True(t, workspace.IsGitRepo(wt.Root), "a worktree on a foreign branch must survive")
	branch, err := workspace.WorktreeBranch(wt.Root)
	require.NoError(t, err)
	assert.Equal(t, "elsewhere/task", branch)
}
