package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func gitIdentity() []string {
	return []string{"-c", "user.name=spike", "-c", "user.email=spike@local", "-c", "commit.gpgsign=false"}
}

func initCanonical(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		full := append([]string{"-C", root}, args...)
		out, err := exec.Command("git", full...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	run("init", "-q", "-b", "main")
	// A real user repository has a committer identity; CI runners have no
	// global git config, and a non-fast-forward MergeBack needs one. Set it
	// repo-locally so the fixture does not depend on the host's git config.
	run("config", "user.name", "spike")
	run("config", "user.email", "spike@local")
	run("config", "commit.gpgsign", "false")
	require.NoError(t, os.WriteFile(filepath.Join(root, "base.txt"), []byte("base\n"), 0o644))
	run("add", "base.txt")
	run(append(gitIdentity(), "commit", "-qm", "base")...)
	return root
}

func commitInWorktree(t *testing.T, wt, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(wt, name), []byte(content), 0o644))
	run := func(args ...string) {
		full := append([]string{"-C", wt}, args...)
		out, err := exec.Command("git", full...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	run("add", name)
	run(append(gitIdentity(), "commit", "-qm", "task "+name)...)
}

func TestAddWorktreeAndCommonDir(t *testing.T) {
	canonical := initCanonical(t)
	base, err := HeadCommit(canonical)
	require.NoError(t, err)
	wt := filepath.Join(t.TempDir(), "wtarea", "flow-task")
	branch := "ennote/flow/task/x"
	require.NoError(t, AddWorktree(canonical, wt, branch, base))

	assert.True(t, IsGitRepo(wt))
	common, err := CommonGitDir(wt)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(canonical, ".git"), common)

	infos, err := ListWorktrees(canonical)
	require.NoError(t, err)
	found := false
	for _, info := range infos {
		if info.Branch == branch {
			found = true
		}
	}
	assert.True(t, found, "new worktree branch must be listed")
}

func TestMergeBackIdempotent(t *testing.T) {
	canonical := initCanonical(t)
	base, err := HeadCommit(canonical)
	require.NoError(t, err)
	wt := filepath.Join(t.TempDir(), "wt")
	branch := "ennote/flow/task/x"
	require.NoError(t, AddWorktree(canonical, wt, branch, base))
	commitInWorktree(t, wt, "a.txt", "A wrote\n")

	require.NoError(t, MergeBack(canonical, branch))
	data, err := os.ReadFile(filepath.Join(canonical, "a.txt"))
	require.NoError(t, err)
	assert.Equal(t, "A wrote\n", string(data))

	// Second merge is a no-op ("Already up to date."), not an error.
	require.NoError(t, MergeBack(canonical, branch))
}

func TestMergeBackConflictReturnsError(t *testing.T) {
	canonical := initCanonical(t)
	base, err := HeadCommit(canonical)
	require.NoError(t, err)
	wtA := filepath.Join(t.TempDir(), "wtA")
	wtB := filepath.Join(t.TempDir(), "wtB")
	wtC := filepath.Join(t.TempDir(), "wtC")
	require.NoError(t, AddWorktree(canonical, wtA, "ennote/flow/a/x", base))
	require.NoError(t, AddWorktree(canonical, wtB, "ennote/flow/b/x", base))
	require.NoError(t, AddWorktree(canonical, wtC, "ennote/flow/c/x", base))
	commitInWorktree(t, wtA, "base.txt", "A line\n")
	commitInWorktree(t, wtB, "base.txt", "B line\n")
	commitInWorktree(t, wtC, "c.txt", "C wrote\n")

	require.NoError(t, MergeBack(canonical, "ennote/flow/a/x"))
	err = MergeBack(canonical, "ennote/flow/b/x")
	require.Error(t, err, "overlapping edit must surface a merge conflict")

	// A failed merge must leave the canonical repository exactly as it was
	// before the call: no in-progress merge state, no conflict markers in the
	// user's working tree. Conflict evidence lives in the retained worktree
	// and branch (plan §15), not as a half-finished merge in the user's repo.
	assert.NoFileExists(t, filepath.Join(canonical, ".git", "MERGE_HEAD"),
		"conflicted merge must be aborted, not left in progress")
	status, err := runGit(canonical, "status", "--porcelain")
	require.NoError(t, err)
	assert.Empty(t, strings.TrimSpace(status), "canonical tree must be clean after a conflicted merge")
	data, err := os.ReadFile(filepath.Join(canonical, "base.txt"))
	require.NoError(t, err)
	assert.Equal(t, "A line\n", string(data), "conflict markers must not leak into the user's file")

	// A later, non-conflicting merge must not be poisoned by the earlier
	// conflict ("You have not concluded your merge" chain failure).
	require.NoError(t, MergeBack(canonical, "ennote/flow/c/x"),
		"a prior conflict must not block subsequent merges")
}

// A merge the USER left in progress in the canonical repo is not ours to
// abort: MergeBack fails (git refuses to start a second merge) but must leave
// the user's MERGE_HEAD and conflict-resolution state untouched.
func TestMergeBackDoesNotAbortAPreExistingUserMerge(t *testing.T) {
	canonical := initCanonical(t)
	base, err := HeadCommit(canonical)
	require.NoError(t, err)
	wtA := filepath.Join(t.TempDir(), "wtA")
	wtB := filepath.Join(t.TempDir(), "wtB")
	require.NoError(t, AddWorktree(canonical, wtA, "ennote/flow/a/x", base))
	require.NoError(t, AddWorktree(canonical, wtB, "ennote/flow/b/x", base))
	commitInWorktree(t, wtA, "base.txt", "A line\n")
	commitInWorktree(t, wtB, "base.txt", "B line\n")
	// Canonical diverges so the user's own merge genuinely conflicts.
	commitInWorktree(t, canonical, "base.txt", "canonical line\n")

	// The user starts their own merge and leaves it conflicted (in progress).
	out, mergeErr := exec.Command("git", "-C", canonical, "merge", "--no-edit", "ennote/flow/a/x").CombinedOutput()
	require.Error(t, mergeErr, "the user's merge must conflict: %s", out)
	require.FileExists(t, filepath.Join(canonical, ".git", "MERGE_HEAD"))

	// Our merge cannot start; it must fail WITHOUT aborting the user's merge.
	err = MergeBack(canonical, "ennote/flow/b/x")
	require.Error(t, err)
	assert.FileExists(t, filepath.Join(canonical, ".git", "MERGE_HEAD"),
		"a pre-existing user merge must not be aborted by MergeBack")
}

func TestRemoveWorktreeDeleteBranchAndPrune(t *testing.T) {
	canonical := initCanonical(t)
	base, err := HeadCommit(canonical)
	require.NoError(t, err)
	wt := filepath.Join(t.TempDir(), "wt")
	branch := "ennote/flow/task/x"
	require.NoError(t, AddWorktree(canonical, wt, branch, base))

	require.NoError(t, RemoveWorktree(canonical, wt))
	require.NoError(t, DeleteBranch(canonical, branch))
	infos, err := ListWorktrees(canonical)
	require.NoError(t, err)
	for _, info := range infos {
		assert.NotEqual(t, branch, info.Branch)
	}

	// Crash simulation: directory gone without remove -> prune reconciles.
	wt2 := filepath.Join(t.TempDir(), "wt2")
	require.NoError(t, AddWorktree(canonical, wt2, "ennote/flow/crash/x", base))
	require.NoError(t, os.RemoveAll(wt2))
	require.NoError(t, PruneWorktrees(canonical))
	infos, err = ListWorktrees(canonical)
	require.NoError(t, err)
	for _, info := range infos {
		assert.NotEqual(t, "ennote/flow/crash/x", info.Branch)
	}
}

func TestValidateBranchRejectsFlagLike(t *testing.T) {
	canonical := initCanonical(t)
	require.Error(t, AddWorktree(canonical, filepath.Join(t.TempDir(), "wt"), "--upload-pack=evil", "HEAD"))
	require.Error(t, MergeBack(canonical, "-x"))
	require.Error(t, DeleteBranch(canonical, ""))
}

func TestWorktreeMountFor(t *testing.T) {
	canonical := initCanonical(t)
	base, err := HeadCommit(canonical)
	require.NoError(t, err)
	wt := filepath.Join(t.TempDir(), "wt")
	branch := "ennote/flow-1/producer/task"
	require.NoError(t, AddWorktree(canonical, wt, branch, base))

	mount, err := WorktreeMountFor(wt, branch)
	require.NoError(t, err)
	common := filepath.Join(canonical, ".git")
	assert.Equal(t, common, mount.CommonDir)
	assert.Equal(t, filepath.Join(common, "refs", "heads", "ennote", "flow-1", "producer"), mount.RefPrefixDir)
	assert.Equal(t, filepath.Join(common, "worktrees", "wt"), mount.AdminDir)
	// The ref prefix directory must exist: git created it with the branch, and
	// bwrap cannot bind a missing source.
	info, err := os.Stat(mount.RefPrefixDir)
	require.NoError(t, err)
	assert.True(t, info.IsDir())

	// The canonical repository is not a linked worktree.
	_, err = WorktreeMountFor(canonical, branch)
	require.Error(t, err)

	// An unnamespaced branch would widen the writable bind to all of refs/heads.
	_, err = WorktreeMountFor(wt, "task")
	require.Error(t, err)
	// One level under the worker namespace would make the whole namespace
	// writable (refs/heads/ennote), including other runs' branches.
	_, err = WorktreeMountFor(wt, WorktreeNamespace+"/task")
	require.Error(t, err)
	require.ErrorContains(t, err, "must live under")
	// A two-segment parent under a DIFFERENT namespace is not the worker's
	// either: the writable bind would land outside refs/heads/ennote.
	_, err = WorktreeMountFor(wt, "other/run/task")
	require.Error(t, err)
	require.ErrorContains(t, err, "must live under")
	// Path-traversal segments must never reach the bind set.
	_, err = WorktreeMountFor(wt, "ennote/../../escape/task")
	require.Error(t, err)
	_, err = WorktreeMountFor(wt, "-x/task")
	require.Error(t, err)
}

func TestBranchesUnder(t *testing.T) {
	canonical := initCanonical(t)
	base, err := HeadCommit(canonical)
	require.NoError(t, err)
	require.NoError(t, AddWorktree(canonical, filepath.Join(t.TempDir(), "wtA"), "ennote/run-1/a/task", base))
	require.NoError(t, AddWorktree(canonical, filepath.Join(t.TempDir(), "wtB"), "ennote/run-1/b/task", base))
	require.NoError(t, AddWorktree(canonical, filepath.Join(t.TempDir(), "wtC"), "ennote/run-2/a/task", base))
	// A run id that merely STARTS with the same characters must not be selected:
	// the cleanup pass deletes every branch this returns, so the prefix has to be
	// slash-bounded.
	require.NoError(t, AddWorktree(canonical, filepath.Join(t.TempDir(), "wtD"), "ennote/run-1x/a/task", base))

	branches, err := BranchesUnder(canonical, "ennote/run-1/")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"ennote/run-1/a/task", "ennote/run-1/b/task"}, branches)
	assert.NotContains(t, branches, "ennote/run-1x/a/task")

	// A directory gone without remove still leaves the branch findable: this is
	// how reconciliation prunes a crash leftover after PruneWorktrees.
	require.NoError(t, os.RemoveAll(filepath.Join(canonical, ".git", "worktrees", "wtA")))
	require.NoError(t, PruneWorktrees(canonical))
	branches, err = BranchesUnder(canonical, "ennote/run-1/")
	require.NoError(t, err)
	assert.Contains(t, branches, "ennote/run-1/a/task")

	_, err = BranchesUnder(canonical, "-flag")
	require.Error(t, err)
	_, err = BranchesUnder(canonical, "ennote/../escape")
	require.Error(t, err)
}

func TestBranchExistsAndCheckRefFormat(t *testing.T) {
	canonical := initCanonical(t)
	base, err := HeadCommit(canonical)
	require.NoError(t, err)
	branch := "ennote/flow-1/producer/task"

	exists, err := BranchExists(canonical, branch)
	require.NoError(t, err)
	assert.False(t, exists)
	require.NoError(t, AddWorktree(canonical, filepath.Join(t.TempDir(), "wt"), branch, base))
	exists, err = BranchExists(canonical, branch)
	require.NoError(t, err)
	assert.True(t, exists)

	require.NoError(t, CheckRefFormat(canonical, branch))
	require.Error(t, CheckRefFormat(canonical, "ennote/../escape"))
	require.Error(t, CheckRefFormat(canonical, "-flag"))
}

// F8: a host without git must produce a diagnosable error at the resolution
// point, not exec's "executable file not found" from an argv deep inside a
// provisioner. PATH is cleared for this test only.
func TestGitExecutableReportsMissingGit(t *testing.T) {
	t.Setenv("PATH", "")
	_, err := GitExecutable()
	require.Error(t, err)
	require.ErrorContains(t, err, "git executable not found on PATH")

	// Every host-side git operation fails closed with the same diagnosable error.
	_, err = HeadCommit(t.TempDir())
	require.Error(t, err)
	require.ErrorContains(t, err, "git executable not found on PATH")
}

// plantHook writes an executable hook that records its own execution, so a test
// can prove host-side git did NOT run repository-controlled code. The marker lives
// outside the repository so no git operation can clean it up.
func plantHook(t *testing.T, canonical, name, marker string) {
	t.Helper()
	hooks := filepath.Join(canonical, ".git", "hooks")
	require.NoError(t, os.MkdirAll(hooks, 0o755))
	script := "#!/bin/sh\necho fired >> \"" + marker + "\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(hooks, name), []byte(script), 0o755))
}

// plantConfig writes repository config through raw git, not the hardened helper:
// the point is to reproduce what an agent inside the sandbox can plant.
func plantConfig(t *testing.T, canonical, key, value string) {
	t.Helper()
	out, err := exec.Command("git", "-C", canonical, "config", key, value).CombinedOutput()
	require.NoError(t, err, string(out))
}

// The default sandbox binds the workspace writable and masks only .ennote, so the
// canonical .git directory is agent-writable. A planted hook or core.fsmonitor must
// not execute when the Worker runs git on the host: that is code execution outside
// bwrap, with the Worker's own privileges and environment.
func TestHostGitDoesNotExecuteRepositoryControlledCode(t *testing.T) {
	canonical := initCanonical(t)
	markers := t.TempDir()
	checkoutMarker := filepath.Join(markers, "post-checkout")
	mergeMarker := filepath.Join(markers, "post-merge")
	plantHook(t, canonical, "post-checkout", checkoutMarker)
	plantHook(t, canonical, "post-merge", mergeMarker)

	base, err := HeadCommit(canonical)
	require.NoError(t, err)
	wt := filepath.Join(t.TempDir(), "wt")
	branch := "ennote/flow/task/x"
	require.NoError(t, AddWorktree(canonical, wt, branch, base))
	assert.NoFileExists(t, checkoutMarker, "worktree add must not run a planted post-checkout hook")

	commitInWorktree(t, wt, "a.txt", "A wrote\n")
	require.NoError(t, MergeBack(canonical, branch))
	assert.NoFileExists(t, mergeMarker, "merge must not run a planted post-merge hook")

	// Planted last on purpose: commitInWorktree drives raw git, which shares the
	// canonical config, so an already-active core.fsmonitor would fire from the
	// fixture instead of from the host-side call under test.
	fsmonitorMarker := filepath.Join(markers, "fsmonitor")
	plantHook(t, canonical, "fsmonitor", fsmonitorMarker)
	plantConfig(t, canonical, "core.fsmonitor", filepath.Join(canonical, ".git", "hooks", "fsmonitor"))
	_, err = WorktreeClean(canonical)
	require.NoError(t, err)
	assert.NoFileExists(t, fsmonitorMarker, "status must not run a planted core.fsmonitor command")
}

func TestHostGitEnvDropsWorkerSecretsAndKeepsIdentity(t *testing.T) {
	t.Setenv("ENNOTE_BOOTSTRAP_TOKEN", "must-not-leak")
	t.Setenv("OPENAI_API_KEY", "must-not-leak")
	environment := hostGitEnv()
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		assert.NotEqual(t, "ENNOTE_BOOTSTRAP_TOKEN", name)
		assert.NotEqual(t, "OPENAI_API_KEY", name)
	}
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	assert.Contains(t, environment, "HOME="+home,
		"git needs HOME to read the committer identity a merge commit requires")
}

func TestGitCmdCarriesHardeningIntoArgvAndEnv(t *testing.T) {
	canonical := initCanonical(t)
	cmd, cancel, err := gitCmd(canonical, "status", "--porcelain")
	require.NoError(t, err)
	defer cancel()

	pairs := 0
	for _, arg := range cmd.Args {
		if arg == "-c" {
			pairs++
		}
	}
	assert.Equal(t, len(hostGitOverrides), pairs, "each override must be passed as its own -c pair")
	for _, override := range hostGitOverrides {
		assert.Contains(t, cmd.Args, override)
	}
	// The subcommand and its arguments stay last: a -c after them would be parsed
	// as an argument to the subcommand instead of overriding config.
	assert.Equal(t, "status", cmd.Args[len(cmd.Args)-2])
	assert.Equal(t, "--porcelain", cmd.Args[len(cmd.Args)-1])
	assert.NotNil(t, cmd.Env, "an unset Env would inherit the Worker's environment")
}
