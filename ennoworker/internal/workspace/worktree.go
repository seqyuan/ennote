package workspace

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Host-side git worktree operations for per-task isolation. These run on the
// Worker host against the canonical repository (the sole file authority), NOT
// inside the sandbox. The orchestrator gates them behind the existing
// workspace trust/approval; this helper only performs the deterministic git
// mechanics. Every command uses an argv slice (no shell), and worker-controlled
// names are validated so they cannot be mistaken for git flags.

// WorktreeInfo is one entry of `git worktree list --porcelain`.
type WorktreeInfo struct {
	Path   string
	Head   string
	Branch string // short branch name (refs/heads/ stripped); "" when detached
}

func gitCmd(canonicalRoot string, args ...string) *exec.Cmd {
	full := append([]string{"-C", canonicalRoot}, args...)
	return exec.Command("git", full...)
}

func runGit(canonicalRoot string, args ...string) (string, error) {
	cmd := gitCmd(canonicalRoot, args...)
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
// can settle the node failed rather than silently losing the merge.
func MergeBack(canonicalRoot, branch string) error {
	if err := validateBranch(branch); err != nil {
		return err
	}
	if _, err := runGit(canonicalRoot, "merge", "--no-edit", branch); err != nil {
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
