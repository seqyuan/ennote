package store

import (
	"context"
	"fmt"
	"time"
)

// ReapOrphans interrupts generation-0 blocking children of terminal parents
// and reconciles terminal child facts. Background and explicit later-generation
// children are parent-owned but intentionally allowed to outlive the parent.
func (r *DelegationRepo) ReapOrphans(ctx context.Context) ([]string, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rows, err := tx.QueryContext(ctx, `SELECT c.id FROM agent_runs c
		JOIN agent_runs p ON p.id=c.parent_run_id
		LEFT JOIN delegation_item_attempts a ON a.child_run_id=c.id
		LEFT JOIN delegation_items i ON i.id=a.item_id
		LEFT JOIN delegation_handles h ON h.group_id=i.group_id
		WHERE c.run_kind='delegated_agent'
		  AND c.status IN ('queued','running','waiting_for_approval','waiting_delegation_admission','waiting_children')
		  AND p.status IN ('succeeded','failed','cancelled','interrupted')
		  AND (a.id IS NULL OR (a.generation=0 AND COALESCE(h.execution_mode,'blocking')='blocking'))
		ORDER BY c.created_at,c.id`)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE agent_runs SET status='interrupted',error_code='parent_terminal',
			error_message='parent Run ended before child finished',finished_at=? WHERE id=? AND status NOT IN ('succeeded','failed','cancelled','interrupted')`,
			now, id); err != nil {
			return nil, err
		}
	}
	// Map every terminal child fact to a terminal item, including children that
	// RecoverActive interrupted before the orphan scan.
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_items SET status=CASE
		WHEN (SELECT status FROM agent_runs WHERE id=child_run_id)='succeeded' THEN 'succeeded'
		WHEN (SELECT status FROM agent_runs WHERE id=child_run_id)='cancelled' THEN 'cancelled'
		ELSE 'failed' END
		WHERE status IN ('pending','running') AND child_run_id IN (
			SELECT id FROM agent_runs WHERE status IN ('succeeded','failed','cancelled','interrupted'))`); err != nil {
		return nil, err
	}
	// Mirror the same facts into the attempt state machine.
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_item_attempts SET status=CASE
		WHEN (SELECT status FROM agent_runs WHERE id=child_run_id)='succeeded' THEN 'succeeded'
		WHEN (SELECT status FROM agent_runs WHERE id=child_run_id)='cancelled' THEN 'cancelled'
		WHEN (SELECT status FROM agent_runs WHERE id=child_run_id)='interrupted' THEN 'interrupted'
		ELSE 'failed' END
		WHERE status IN ('queued','running') AND child_run_id IN (
			SELECT id FROM agent_runs WHERE status IN ('succeeded','failed','cancelled','interrupted'))`); err != nil {
		return nil, err
	}
	// Settle generations whose generation-scoped attempts are all terminal,
	// regardless of whether the group status update below has run yet. Item
	// substrate columns are frozen at generation 0 and never gate later rounds.
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_group_generations SET status='settled',completed_at=?
		WHERE status IN ('queued','running')
		  AND NOT EXISTS (SELECT 1 FROM delegation_item_attempts a JOIN delegation_items i ON i.id=a.item_id
			WHERE i.group_id=delegation_group_generations.group_id
			  AND a.generation=delegation_group_generations.generation
			  AND a.status IN ('queued','running'))`,
		now); err != nil {
		return nil, err
	}
	// Reconcile every terminal child reservation, including children that were
	// never selected by the orphan scan above. Idempotent via root_reconciled_at.
	terminalRows, err := tx.QueryContext(ctx, `SELECT child_run_id FROM delegation_item_attempts
		WHERE child_run_id IN (
			SELECT id FROM agent_runs WHERE status IN ('succeeded','failed','cancelled','interrupted'))`)
	if err != nil {
		return nil, err
	}
	terminalChildIDs := make([]string, 0)
	for terminalRows.Next() {
		var id string
		if err := terminalRows.Scan(&id); err != nil {
			terminalRows.Close()
			return nil, err
		}
		terminalChildIDs = append(terminalChildIDs, id)
	}
	if err := terminalRows.Close(); err != nil {
		return nil, err
	}
	for _, id := range terminalChildIDs {
		if err := reconcileRootBudgetTx(ctx, tx, id); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_groups SET status=CASE
		WHEN (SELECT status FROM agent_runs WHERE id=parent_run_id)='cancelled' THEN 'cancelled'
		ELSE 'settled' END
		WHERE status IN ('pending','waiting_admission','waiting_children')
		  AND NOT EXISTS (SELECT 1 FROM delegation_items i WHERE i.group_id=delegation_groups.id
			AND i.status IN ('pending','running'))`); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}

// RecoverDelegation settles every generation whose attempts are all terminal
// and re-reconciles terminal child budgets. It runs after RecoverActive and
// ReapOrphans in the startup sequence and is fully idempotent.
func (r *DelegationRepo) RecoverDelegation(ctx context.Context) ([]string, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	// Re-advance the dynamic task graph for every group before the settlement
	// scan: a crash between an attempt settling and its dependent tasks being
	// marked blocked leaves queued attempts that would otherwise stall the
	// generation settlement below. advanceDagTx is idempotent, so re-running it
	// here is safe (ready successors are enqueued by the recovery main path).
	groupRows, err := tx.QueryContext(ctx, `SELECT id FROM delegation_groups`)
	if err != nil {
		return nil, err
	}
	var groupIDs []string
	for groupRows.Next() {
		var groupID string
		if err := groupRows.Scan(&groupID); err != nil {
			groupRows.Close()
			return nil, err
		}
		groupIDs = append(groupIDs, groupID)
	}
	groupErr := groupRows.Err()
	groupCloseErr := groupRows.Close()
	if groupErr != nil || groupCloseErr != nil {
		return nil, fmt.Errorf("scan delegation groups for DAG recovery: %w", groupErr)
	}
	for _, groupID := range groupIDs {
		// Recovery needs advanceDagTx here to reconstruct durable blocked
		// states before generation settlement. Ready child IDs are deliberately
		// ignored: startup subsequently passes queued Runs through
		// ReadyChildrenForEnqueue, which performs the actual enqueue decision.
		if _, err := advanceDagTx(ctx, tx, groupID); err != nil {
			return nil, fmt.Errorf("advance task graph for group %s during recovery: %w", groupID, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_group_generations SET status='settled',completed_at=?
		WHERE status IN ('queued','running')
		  AND NOT EXISTS (SELECT 1 FROM delegation_item_attempts a JOIN delegation_items i ON i.id=a.item_id
			WHERE i.group_id=delegation_group_generations.group_id
			  AND a.generation=delegation_group_generations.generation
			  AND a.status IN ('queued','running'))`,
		now); err != nil {
		return nil, err
	}
	// Approved authorizations whose generation never materialized (a crash
	// between the generation insert and child creation) fail the generation
	// closed so the operator can retry from the previous selection.
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_group_generations SET status='failed',completed_at=?
		WHERE status='awaiting_authorization' AND group_id IN (
			SELECT ar.group_id FROM delegation_approval_requests ar
			WHERE ar.status='rejected' AND ar.generation=delegation_group_generations.generation)`,
		now); err != nil {
		return nil, err
	}
	// Reconcile every terminal child reservation exactly once.
	terminalRows, err := tx.QueryContext(ctx, `SELECT child_run_id FROM delegation_item_attempts
		WHERE child_run_id IN (
			SELECT id FROM agent_runs WHERE status IN ('succeeded','failed','cancelled','interrupted'))`)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0)
	for terminalRows.Next() {
		var id string
		if err := terminalRows.Scan(&id); err != nil {
			terminalRows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := terminalRows.Close(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := reconcileRootBudgetTx(ctx, tx, id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return nil, nil
}
