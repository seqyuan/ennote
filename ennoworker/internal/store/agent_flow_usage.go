package store

// Billing a flow child's spend into the flow ledger, exactly once. Split out of
// agent_flow_runs.go to keep that file within its size ceiling.

import (
	"context"
	"time"
)

// FoldChildUsage bills one child's spend into its flow's ledger exactly once, and
// returns the flow's total after the increment.
//
// flow_child_usage is the idempotency record. Claiming it and incrementing the
// ledger share one transaction, so the crash window between billing and the
// checkpoint commit replays as a no-op instead of a second charge, and a lost
// checkpoint CAS cannot bill a child another orchestrator already billed.
//
// Billing is deliberately NOT conditional on winning the checkpoint CAS: the child
// spent those tokens whichever orchestrator folds it. What must hold is that it is
// billed once, and that is what the record guarantees — which is why this needs no
// reordering of the failure paths that also read the total.
//
// The record is its own table rather than a column on run_budgets: that would couple
// flow billing to the delegation substrate's rows existing, and the child provider is
// a seam whose implementations need not reserve a budget row.
func (r *AgentFlowRunRepo) FoldChildUsage(ctx context.Context, runID, childID string, tokens int64) (int64, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	now := heroTime(time.Now().UTC())
	res, err := tx.ExecContext(ctx, `INSERT INTO flow_child_usage
		(flow_run_id, child_run_id, tokens, folded_at) VALUES (?,?,?,?)
		ON CONFLICT (flow_run_id, child_run_id) DO NOTHING`, runID, childID, tokens, now)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		epochClause, epochArgs := flowEpochGuard(ctx, "run_agent_flow", "run_id")
		args := append([]any{tokens, now, runID}, epochArgs...)
		var total int64
		if err := tx.QueryRowContext(ctx, `UPDATE run_agent_flow SET
			total_tokens_used=total_tokens_used+?, updated_at=? WHERE run_id=?`+epochClause+`
			RETURNING total_tokens_used`, args...).Scan(&total); err != nil {
			return 0, err
		}
		if err := tx.Commit(); err != nil {
			return 0, err
		}
		return total, nil
	}
	// Already billed — by an earlier attempt, a recovery, or another orchestrator.
	// Add nothing and report the durable total.
	var total int64
	if err := tx.QueryRowContext(ctx,
		`SELECT total_tokens_used FROM run_agent_flow WHERE run_id=?`, runID).Scan(&total); err != nil {
		return 0, err
	}
	return total, nil
}
