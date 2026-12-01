package agentflow

// Worktree settlement: the host-side merge/discard of one writer's isolated
// worktree at the checkpoint boundary, and the run-exit reconciliation that
// prunes orphans. The orchestrator stays a pure state machine — the git effects
// live behind the SettleWorktree / ReconcileWorktrees seams (wired in
// cmd/ennoworker), and this file only decides WHEN each is called and what a
// failure does to the node.

import (
	"context"
	"fmt"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// worktreeMergeFailedCode is the node error code of a succeeded writer whose
// branch could not be merged into the canonical HEAD. It is NOT retryable: a
// conflict does not resolve by re-running the same task, and the worktree and
// branch are kept as the evidence a human (or a later fixer) needs.
const worktreeMergeFailedCode = "worktree_merge_failed"

// mergeNodeWorktree merges one completed writer's worktree into the canonical
// workspace BEFORE its completed checkpoint is written (completed ⇒ merged).
// It is a no-op for a node without a worktree or a runtime without the seam.
// The session is resolved from the run row only when there is something to
// merge, so a flow without isolation pays no extra read.
func (o *Orchestrator) mergeNodeWorktree(ctx context.Context, runID string, node *domain.RunAgentFlowNode) error {
	if node.Worktree == nil || o.SettleWorktree == nil {
		return nil
	}
	flow, err := o.Store.GetRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("resolve flow session for worktree merge: %w", err)
	}
	return o.SettleWorktree(ctx, flow.SessionID, node.Worktree, true)
}

// discardNodeWorktree removes a failed/cancelled/blocked writer's worktree
// WITHOUT merging: its work is not landed. Best effort — the node's terminal
// fact is the authority, and a leftover directory is pruned by the run-exit
// reconciliation. A merge failure keeps its worktree (the branch is the
// conflict evidence), so that code is the one exception.
func (o *Orchestrator) discardNodeWorktree(ctx context.Context, runID string, node *domain.RunAgentFlowNode, code string) {
	if node.Worktree == nil || o.SettleWorktree == nil || code == worktreeMergeFailedCode {
		return
	}
	flow, err := o.Store.GetRun(ctx, runID)
	if err != nil {
		return
	}
	_ = o.SettleWorktree(ctx, flow.SessionID, node.Worktree, false)
}

// reconcileRunWorktrees prunes the run's orphaned worktrees at the run loop's
// exit (normal completion, failure, cancel, recovery, shutdown). A node that
// still carries a worktree fact claims its branch; everything else in the run's
// namespace is an orphan — a crash between the checkpoint clear and the remove,
// or a cleanup that failed after a successful merge — and is removed. Best
// effort: a prune failure never changes the run's own outcome.
func (o *Orchestrator) reconcileRunWorktrees(ctx context.Context, runID, sessionID string) {
	if o.ReconcileWorktrees == nil {
		return
	}
	nodes, err := o.Store.ListNodes(ctx, runID)
	if err != nil {
		return
	}
	keep := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if node != nil && node.Worktree != nil {
			keep = append(keep, node.Worktree.Branch)
		}
	}
	_ = o.ReconcileWorktrees(ctx, sessionID, runID, keep)
}
