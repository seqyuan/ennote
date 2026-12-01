package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
)

// flowCanonicalRoot resolves the session→project→canonical workspace chain the
// provisioner, settler and reconciler share: one lookup decides what counts as
// the canonical repository for every host-side worktree operation.
func flowCanonicalRoot(ctx context.Context, sessions *sessionstore.Manager,
	projectFiles *projectstore.Store, sessionID string) (string, error) {
	session, err := sessions.FindByID(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("load flow session: %w", err)
	}
	// A missing Session is a fact, not a crash: the caller (a cleanup pass over
	// worktrees outliving their run) must be able to say "cannot resolve" and
	// keep what it found.
	if session == nil {
		return "", fmt.Errorf("flow session %s not found", sessionID)
	}
	record, err := projectFiles.FindWorkspaceByProjectID(ctx, session.ProjectID)
	if err != nil {
		return "", fmt.Errorf("load flow workspace: %w", err)
	}
	return workspace.CanonicalWorkspaceRoot(record.HostPath)
}

// flowWorktreeProvisioner builds the orchestrator's ProvisionWorktree injection
// for parallelism.isolation=worktree. A nil result is the documented fallback to
// the shared canonical workspace (degraded sandbox or non-git project); an error
// is fail-closed and settles the writer task failed.
func flowWorktreeProvisioner(sessions *sessionstore.Manager, projectFiles *projectstore.Store,
	homeDir, sandbox string) func(context.Context, string, string, *domain.RunAgentFlowNode) (*domain.FlowWorktree, error) {
	return func(ctx context.Context, sessionID, flowRunID string, node *domain.RunAgentFlowNode) (*domain.FlowWorktree, error) {
		if workspace.SandboxMode(sandbox) != workspace.SandboxBubblewrap {
			return nil, nil
		}
		canonicalRoot, err := flowCanonicalRoot(ctx, sessions, projectFiles, sessionID)
		if err != nil {
			return nil, err
		}
		if !workspace.IsGitRepo(canonicalRoot) {
			return nil, nil
		}
		// An infra-hold or retry re-dispatches the same node: while its worktree
		// directory survives, the task keeps its branch and any work in it.
		if node.Worktree != nil {
			if info, statErr := os.Stat(node.Worktree.Root); statErr == nil && info.IsDir() &&
				workspace.IsGitRepo(node.Worktree.Root) {
				return node.Worktree, nil
			}
		}
		branch := workspace.WorktreeNamespace + "/" + flowRunID + "/" + node.Handle + "/task"
		if err := workspace.CheckRefFormat(canonicalRoot, branch); err != nil {
			return nil, fmt.Errorf("worktree branch name: %w", err)
		}
		wtRoot := filepath.Join(homeDir, "runtime", "worktrees", flowRunID, node.Handle)
		// Reconcile a crashed previous attempt: its directory may be gone while
		// the admin entry and branch survive, and worktree add -b refuses both.
		// The branch namespace is worker-owned, so discarding a stale one loses
		// no user history.
		if err := workspace.PruneWorktrees(canonicalRoot); err != nil {
			return nil, err
		}
		if exists, branchErr := workspace.BranchExists(canonicalRoot, branch); branchErr != nil {
			return nil, branchErr
		} else if exists {
			if err := workspace.DeleteBranch(canonicalRoot, branch); err != nil {
				return nil, err
			}
		}
		base, err := workspace.HeadCommit(canonicalRoot)
		if err != nil {
			return nil, err
		}
		if err := workspace.AddWorktree(canonicalRoot, wtRoot, branch, base); err != nil {
			return nil, err
		}
		if err := excludeEnnoteDir(wtRoot, branch); err != nil {
			return nil, err
		}
		return &domain.FlowWorktree{Root: wtRoot, Branch: branch, BaseCommit: base}, nil
	}
}

// flowWorktreeSettler builds the orchestrator's SettleWorktree injection. A
// merge lands the writer's branch in the canonical HEAD (idempotent) and removes
// the worktree directory; the merged branch is left for the run-exit
// reconciliation to delete, so a crash between the merge and the checkpoint
// replays as a no-op merge. Cleanup after a landed merge is best effort — a
// leftover directory is an orphan the reconciler prunes, not a reason to fail a
// task whose work is already in the user's history. A discard removes directory
// and branch without merging.
func flowWorktreeSettler(sessions *sessionstore.Manager, projectFiles *projectstore.Store) func(context.Context, string, *domain.FlowWorktree, bool) error {
	return func(ctx context.Context, sessionID string, worktree *domain.FlowWorktree, merge bool) error {
		canonicalRoot, err := flowCanonicalRoot(ctx, sessions, projectFiles, sessionID)
		if err != nil {
			return err
		}
		if merge {
			if err := workspace.MergeBack(canonicalRoot, worktree.Branch); err != nil {
				return err
			}
		}
		if info, statErr := os.Stat(worktree.Root); statErr == nil && info.IsDir() {
			removeErr := workspace.RemoveWorktree(canonicalRoot, worktree.Root)
			if removeErr != nil && !merge {
				return removeErr
			}
		} else {
			// The directory is already gone (a crash replay): reconcile the stale
			// admin entry instead of failing on a worktree git cannot find.
			_ = workspace.PruneWorktrees(canonicalRoot)
		}
		if !merge {
			if exists, branchErr := workspace.BranchExists(canonicalRoot, worktree.Branch); branchErr != nil {
				return branchErr
			} else if exists {
				return workspace.DeleteBranch(canonicalRoot, worktree.Branch)
			}
		}
		return nil
	}
}

// flowWorktreeReconciler builds the orchestrator's ReconcileWorktrees injection:
// at the run loop's exit, remove every worktree and branch in the run's namespace
// that no node fact claims. Per-item failures are best effort (the next exit
// retries); a listing failure is returned so the caller's log carries it.
func flowWorktreeReconciler(sessions *sessionstore.Manager, projectFiles *projectstore.Store) func(context.Context, string, string, []string) error {
	return func(ctx context.Context, sessionID, flowRunID string, keepBranches []string) error {
		canonicalRoot, err := flowCanonicalRoot(ctx, sessions, projectFiles, sessionID)
		if err != nil {
			return err
		}
		if !workspace.IsGitRepo(canonicalRoot) {
			return nil
		}
		keep := make(map[string]bool, len(keepBranches))
		for _, branch := range keepBranches {
			keep[branch] = true
		}
		prefix := workspace.WorktreeNamespace + "/" + flowRunID + "/"
		_ = workspace.PruneWorktrees(canonicalRoot)
		infos, err := workspace.ListWorktrees(canonicalRoot)
		if err != nil {
			return err
		}
		for _, info := range infos {
			if strings.HasPrefix(info.Branch, prefix) && !keep[info.Branch] {
				_ = workspace.RemoveWorktree(canonicalRoot, info.Path)
			}
		}
		branches, err := workspace.BranchesUnder(canonicalRoot, prefix)
		if err != nil {
			return err
		}
		for _, branch := range branches {
			if !keep[branch] {
				_ = workspace.DeleteBranch(canonicalRoot, branch)
			}
		}
		return nil
	}
}

// excludeEnnoteDir keeps the sandbox's .ennote tmpfs mountpoint out of the
// worktree's git status: bwrap materializes an empty .ennote directory in the
// worktree, and without a per-worktree exclude a child could commit it into the
// user's history.
func excludeEnnoteDir(wtRoot, branch string) error {
	mount, err := workspace.WorktreeMountFor(wtRoot, branch)
	if err != nil {
		return err
	}
	excludePath := filepath.Join(mount.AdminDir, "info", "exclude")
	// git creates no info/ directory in a linked worktree's admin dir.
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o700); err != nil {
		return fmt.Errorf("create worktree exclude dir: %w", err)
	}
	data, err := os.ReadFile(excludePath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read worktree exclude: %w", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == ".ennote/" {
			return nil
		}
	}
	f, err := os.OpenFile(excludePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open worktree exclude: %w", err)
	}
	defer f.Close()
	if _, err := f.WriteString("\n.ennote/\n"); err != nil {
		return fmt.Errorf("append worktree exclude: %w", err)
	}
	return nil
}
