package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/safeenv"
)

// Host-side git worktree operations for per-task isolation. These run on the
// Worker host against the canonical repository (the sole file authority), NOT
// inside the sandbox. The orchestrator gates them behind the existing
// workspace trust/approval; this helper only performs the deterministic git
// mechanics. Every command uses an argv slice (no shell), and worker-controlled
// names are validated so they cannot be mistaken for git flags.
//
// Running outside the sandbox makes this the one place where repository-controlled
// configuration would otherwise execute with the Worker's own privileges: the
// default sandbox binds the workspace writable and masks only .ennote, so an
// agent can plant .git/config or .git/hooks and wait for a worktree operation to
// run it. Every invocation therefore overrides the execution-capable git knobs,
// drops the ambient environment, and carries a deadline.

// WorktreeInfo is one entry of `git worktree list --porcelain`.
type WorktreeInfo struct {
	Path   string
	Head   string
	Branch string // short branch name (refs/heads/ stripped); "" when detached
}

// WorktreeNamespace is the ref namespace worker worktree branches live under:
// ennote/<flowRunID>/<handle>/task. It is exported so provisioners, reconcilers
// and the mount narrowing all derive from one constant instead of a format
// string each.
const WorktreeNamespace = "ennote"

// GitExecutable resolves the git binary host-side worktree operations run. It is
// the single detection point (plan §2 D14): a missing git yields a diagnosable
// error here instead of exec's "executable file not found" surfacing from the
// first argv. Not cached, so a test can make git absent by clearing PATH.
func GitExecutable() (string, error) {
	binary, err := exec.LookPath("git")
	if err != nil {
		return "", fmt.Errorf("git executable not found on PATH (required for worktree isolation): %w", err)
	}
	return binary, nil
}

// hostGitTimeout bounds one host-side git invocation. A wedged git (a network
// filesystem, a lock held by a crashed attempt) must not pin the orchestrator
// goroutine that called it.
const hostGitTimeout = 2 * time.Minute

// hostGitOverrides neutralizes the git knobs whose value is a command to execute.
// -c outranks system, global and repository config alike, so a planted .git/config
// cannot reintroduce them. Signing is disabled rather than pointed at a stub
// program: an unsigned worker merge is honest, a fake gpg.program would forge a
// signature.
//
// Not covered here: attribute-driven filter, merge and textconv drivers, which
// need a planted attributes file as well as a config entry and cannot be
// enumerated by name. They are closed at the sandbox boundary instead: the
// default workspace binds .git/config, .git/hooks and .git/info read-only
// (buildBwrapArgsMode), as the worktree mount already does.
var hostGitOverrides = []string{
	"core.hooksPath=/dev/null",
	"core.fsmonitor=false",
	"core.pager=cat",
	"core.editor=true",
	"diff.external=",
	"commit.gpgSign=false",
}

// hostGitEnv keeps the locale/PATH allowlist and adds HOME back, because git reads
// the committer identity a merge commit needs from ~/.gitconfig. Everything else
// the Worker holds — provider keys above all — stays out of the child.
func hostGitEnv() []string {
	environment := safeenv.Whitelist()
	if home, err := os.UserHomeDir(); err == nil {
		environment = append(environment, "HOME="+home)
	}
	return environment
}

func gitCmd(canonicalRoot string, args ...string) (*exec.Cmd, context.CancelFunc, error) {
	binary, err := GitExecutable()
	if err != nil {
		return nil, nil, err
	}
	full := []string{"-C", canonicalRoot, "--no-pager", "--no-optional-locks"}
	for _, override := range hostGitOverrides {
		full = append(full, "-c", override)
	}
	full = append(full, args...)
	ctx, cancel := context.WithTimeout(context.Background(), hostGitTimeout)
	cmd := exec.CommandContext(ctx, binary, full...)
	cmd.Env = hostGitEnv()
	return cmd, cancel, nil
}

func runGit(canonicalRoot string, args ...string) (string, error) {
	cmd, cancel, err := gitCmd(canonicalRoot, args...)
	if err != nil {
		return "", err
	}
	defer cancel()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func validateBranch(branch string) error {
	if branch == "" || strings.HasPrefix(branch, "-") {
		return fmt.Errorf("invalid worktree branch %q", branch)
	}
	return nil
}

// AddWorktree creates a linked worktree at wtRoot on a new branch rooted at
// baseCommit (a canonical commit-ish). The branch must live under a dedicated
// worker namespace so its ref prefix directory can be the only writable ref
// path in the sandbox. Parent directories of wtRoot are created as needed.
func AddWorktree(canonicalRoot, wtRoot, branch, baseCommit string) error {
	if err := validateBranch(branch); err != nil {
		return err
	}
	if strings.TrimSpace(baseCommit) == "" {
		return fmt.Errorf("worktree base commit is required")
	}
	if err := os.MkdirAll(filepath.Dir(wtRoot), 0o700); err != nil {
		return fmt.Errorf("create worktree parent: %w", err)
	}
	if _, err := runGit(canonicalRoot, "worktree", "add", "-b", branch, wtRoot, baseCommit); err != nil {
		return err
	}
	return nil
}

// MergeBack merges branch into the canonical current HEAD (D9-a). It is
// idempotent: an already-merged branch yields "Already up to date." and
// succeeds. A conflict or dirty canonical tree returns an error so the caller
// can settle the node failed rather than silently losing the merge. On
// failure the merge is aborted best-effort so the canonical repository is
// left exactly as it was before the call: a half-finished merge (MERGE_HEAD,
// conflict markers) would pollute the user's working tree and chain-fail
// every later merge. Conflict evidence is preserved by the caller in the
// retained worktree and branch (plan §15), not in the canonical repo. A merge
// the USER already left in progress is not ours to abort: git refuses to
// start a second merge, and that refusal must leave the user's state intact.
func MergeBack(canonicalRoot, branch string) error {
	if err := validateBranch(branch); err != nil {
		return err
	}
	// rev-parse succeeds only when MERGE_HEAD exists, i.e. a merge is already
	// in progress before this call. It is git-native, so it works for any
	// gitdir layout.
	_, preMergeErr := runGit(canonicalRoot, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	userMergeInProgress := preMergeErr == nil
	if _, err := runGit(canonicalRoot, "merge", "--no-edit", branch); err != nil {
		// Best effort, and only for a merge THIS call started: when the merge
		// never began (dirty tree refusal) there is nothing to abort and the
		// command errors harmlessly; when the user's own merge is in progress,
		// aborting would destroy their conflict-resolution state.
		if !userMergeInProgress {
			_, _ = runGit(canonicalRoot, "merge", "--abort")
		}
		return err
	}
	return nil
}

// RemoveWorktree force-removes a linked worktree (its directory and admin
// entry). Force is required because a failed/cancelled task may leave
// uncommitted changes. It does not delete the branch.
func RemoveWorktree(canonicalRoot, wtRoot string) error {
	if _, err := runGit(canonicalRoot, "worktree", "remove", "--force", wtRoot); err != nil {
		return err
	}
	return nil
}

// DeleteBranch force-deletes a worker worktree branch after merge or discard.
func DeleteBranch(canonicalRoot, branch string) error {
	if err := validateBranch(branch); err != nil {
		return err
	}
	if _, err := runGit(canonicalRoot, "branch", "-D", branch); err != nil {
		return err
	}
	return nil
}

// PruneWorktrees reconciles stale admin entries whose directories are gone
// (e.g. after a crash). Safe to call repeatedly.
func PruneWorktrees(canonicalRoot string) error {
	_, err := runGit(canonicalRoot, "worktree", "prune")
	return err
}

// ListWorktrees returns the canonical worktree set for crash reconciliation.
func ListWorktrees(canonicalRoot string) ([]WorktreeInfo, error) {
	out, err := runGit(canonicalRoot, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var infos []WorktreeInfo
	var cur *WorktreeInfo
	flush := func() {
		if cur != nil {
			infos = append(infos, *cur)
			cur = nil
		}
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur = &WorktreeInfo{Path: strings.TrimPrefix(line, "worktree ")}
		case cur != nil && strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimPrefix(line, "HEAD ")
		case cur != nil && strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		}
	}
	flush()
	return infos, nil
}

// HeadCommit resolves the canonical current HEAD commit (the worktree base).
func HeadCommit(canonicalRoot string) (string, error) {
	out, err := runGit(canonicalRoot, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// BranchExists reports whether refs/heads/<branch> exists in the canonical
// repository, so a provisioner can reconcile a stale worker branch left by a
// crashed attempt before re-creating it.
func BranchExists(canonicalRoot, branch string) (bool, error) {
	if err := validateBranch(branch); err != nil {
		return false, err
	}
	cmd, cancel, err := gitCmd(canonicalRoot, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return false, err
	}
	defer cancel()
	err = cmd.Run()
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("git show-ref refs/heads/%s: %w", branch, err)
}

// CheckRefFormat validates a branch name against git's own ref-format rules
// (beyond the flag-injection guard validateBranch covers).
func CheckRefFormat(canonicalRoot, branch string) error {
	if err := validateBranch(branch); err != nil {
		return err
	}
	_, err := runGit(canonicalRoot, "check-ref-format", "refs/heads/"+branch)
	return err
}

// BranchesUnder lists the short branch names under refs/heads/<prefix>, so
// reconciliation can find a run's leftover branches even after their worktree
// directories are gone (a crash between the checkpoint and the cleanup).
func BranchesUnder(canonicalRoot, prefix string) ([]string, error) {
	if prefix == "" || strings.HasPrefix(prefix, "-") || strings.Contains(prefix, "..") {
		return nil, fmt.Errorf("invalid branch prefix %q", prefix)
	}
	out, err := runGit(canonicalRoot, "for-each-ref", "--format=%(refname:short)", "refs/heads/"+prefix)
	if err != nil {
		return nil, err
	}
	var branches []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			branches = append(branches, line)
		}
	}
	return branches, nil
}

// WorktreeMountFor derives the narrowed git-directory bind set for a linked
// worktree at root whose task branch is branch. RefPrefixDir is the branch's
// parent directory under the common refs/heads (git ref locks need the parent
// directory writable, so a file-level bind is not enough). The branch must be
// namespaced UNDER WorktreeNamespace with at least one more segment: an
// unnamespaced branch would widen the writable bind to all of refs/heads, and a
// branch one level under the namespace (ennote/x) would make the whole worker
// namespace writable, both recreating the shared-gitdir write hole the
// narrowing exists to close. Resolution is filesystem-only (no git binary),
// like CommonGitDir.
func WorktreeMountFor(root, branch string) (*WorktreeMount, error) {
	if err := validateBranch(branch); err != nil {
		return nil, err
	}
	parent := path.Dir(branch)
	if parent == "." || parent == "/" || strings.HasPrefix(parent, "../") ||
		strings.Contains(branch, "..") || strings.HasPrefix(branch, "/") {
		return nil, fmt.Errorf("worktree branch %q must be namespaced under a ref prefix directory", branch)
	}
	// Require ennote/<run>/...: the writable ref prefix is then at most
	// refs/heads/ennote/<run>, never the whole worker namespace.
	segments := strings.Split(parent, "/")
	if len(segments) < 2 || segments[0] != WorktreeNamespace {
		return nil, fmt.Errorf("worktree branch %q must live under %s/<flowRunID>/", branch, WorktreeNamespace)
	}
	admin, common, err := resolveGitDirs(root)
	if err != nil {
		return nil, err
	}
	if admin == common {
		return nil, fmt.Errorf("not a linked worktree: %s", root)
	}
	// The empty mask file is created here rather than in a provisioner so every
	// consumer of the mount (execution, acceptance, checks) gets it, and a
	// sandboxed git that finds no alternates file reads an empty one instead of
	// warning on an inaccessible path. Best effort: without it bwrap falls back
	// to /dev/null, which still refuses the write.
	// O_TRUNC is load-bearing: the file is bound as alternates, so a leftover
	// with content (an older Ennote, a hand-edited file) must never survive as
	// the mask — it would inject an object-store redirect on the next sandbox.
	mask := filepath.Join(admin, "info", "ennote-empty")
	if err := os.MkdirAll(filepath.Dir(mask), 0o700); err == nil {
		if f, err := os.OpenFile(mask, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err == nil {
			_ = f.Close()
		}
	}
	return &WorktreeMount{
		CommonDir:       common,
		RefPrefixDir:    filepath.Join(common, "refs", "heads", filepath.FromSlash(parent)),
		RefLogPrefixDir: filepath.Join(common, "logs", "refs", "heads", filepath.FromSlash(parent)),
		AlternatesMask:  mask,
		AdminDir:        admin,
	}, nil
}

// WorktreeClean reports whether a linked worktree has no local modifications,
// including untracked files. A dirty worktree may be the only surviving
// evidence of a failed task, so a host-side cleanup keeps it.
func WorktreeClean(root string) (bool, error) {
	out, err := runGit(root, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "", nil
}

// BranchMergedInto reports whether branch is an ancestor of commit, i.e. its
// work is already in the canonical history. `merge-base --is-ancestor` exits 1
// for "no", so that exact code is a false answer, not a failure.
func BranchMergedInto(canonicalRoot, branch, commit string) (bool, error) {
	if err := validateBranch(branch); err != nil {
		return false, err
	}
	if strings.TrimSpace(commit) == "" {
		return false, fmt.Errorf("merge target commit is required")
	}
	cmd, cancel, err := gitCmd(canonicalRoot, "merge-base", "--is-ancestor", branch, commit)
	if err != nil {
		return false, err
	}
	defer cancel()
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return false, nil
		}
		return false, fmt.Errorf("git merge-base --is-ancestor %s %s: %w", branch, commit, err)
	}
	return true, nil
}

// WorktreeBranch returns the short branch a linked worktree has checked out, or
// "" for a detached HEAD, so a cleanup pass can confirm the checkout is still
// inside the namespace it is about to delete.
func WorktreeBranch(root string) (string, error) {
	out, err := runGit(root, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	branch := strings.TrimSpace(out)
	if branch == "HEAD" {
		return "", nil
	}
	return branch, nil
}
