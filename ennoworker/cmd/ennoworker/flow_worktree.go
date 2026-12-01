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
		session, err := sessions.FindByID(ctx, sessionID)
		if err != nil {
			return nil, fmt.Errorf("load flow session: %w", err)
		}
		record, err := projectFiles.FindWorkspaceByProjectID(ctx, session.ProjectID)
		if err != nil {
			return nil, fmt.Errorf("load flow workspace: %w", err)
		}
		canonicalRoot, err := workspace.CanonicalWorkspaceRoot(record.HostPath)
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
		branch := "ennote/" + flowRunID + "/" + node.Handle + "/task"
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