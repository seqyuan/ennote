package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// dagItemView is one delegation item with its latest attempt status and child
// Run status, used by the dynamic task graph scheduler. For retry generations
// the view follows the newest attempt (the frozen item substrate columns never
// rewrite, so they cannot gate scheduling).
type dagItemView struct {
	ID            string
	Name          string
	Status        string
	AttemptChild  string
	Depends       []string
	AttemptStatus string
	RunStatus     string
}

// loadDagItemsTx loads all items of a group with their latest attempt status
// and child Run status. The latest attempt is the effective execution state
// for scheduling: for generation 0 it mirrors the item substrate columns; for
// retry generations it reflects the newest attempt without rewriting the
// frozen item row.
func loadDagItemsTx(ctx context.Context, tx *sql.Tx, groupID string) ([]dagItemView, error) {
	rows, err := tx.QueryContext(ctx, `SELECT i.id, i.name, i.status, i.depends_json,
		COALESCE((SELECT a.child_run_id FROM delegation_item_attempts a
			WHERE a.item_id=i.id ORDER BY a.generation DESC, a.created_at DESC LIMIT 1), COALESCE(i.child_run_id,'')) AS attempt_child_run_id,
		COALESCE((SELECT a.status FROM delegation_item_attempts a
			WHERE a.item_id=i.id ORDER BY a.generation DESC, a.created_at DESC LIMIT 1), i.status) AS attempt_status,
		COALESCE((SELECT ar.status FROM agent_runs ar WHERE ar.id=(
			SELECT a.child_run_id FROM delegation_item_attempts a
			WHERE a.item_id=i.id ORDER BY a.generation DESC, a.created_at DESC LIMIT 1)), '') AS run_status
		FROM delegation_items i WHERE i.group_id=?`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []dagItemView
	for rows.Next() {
		var view dagItemView
		var dependsJSON string
		if err := rows.Scan(&view.ID, &view.Name, &view.Status, &dependsJSON, &view.AttemptChild, &view.AttemptStatus, &view.RunStatus); err != nil {
			return nil, err
		}
		if dependsJSON != "" && dependsJSON != "[]" {
			if err := json.Unmarshal([]byte(dependsJSON), &view.Depends); err != nil {
				return nil, fmt.Errorf("decode depends for task %s: %w", view.Name, err)
			}
		}
		items = append(items, view)
	}
	return items, rows.Err()
}

// advanceDagTx advances the dynamic task graph inside a Finalize transaction:
// dependent tasks whose dependencies reached a terminal failure are marked
// blocked (item + queued attempt), and dependent tasks whose dependencies all
// succeeded are reported ready for enqueue. Blocked state propagates
// transitively (a blocked dependency blocks its descendants) by iterating
// until stable, and ready tasks must still be queued at the Run level so
// already-started successors are never re-reported. A blocked item with a
// fresh retry attempt is unblocked (item substrate reset to running) when its
// dependencies all succeed, so a successful dependency retry lifts its blocked
// descendants. It is idempotent: re-running it after any attempt settles
// re-evaluates every non-terminal item against the latest attempt states.
// Blocked tasks never consume budget because their attempts never start.
func advanceDagTx(ctx context.Context, tx *sql.Tx, groupID string) ([]string, error) {
	items, err := loadDagItemsTx(ctx, tx, groupID)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	hasDependencies := false
	for index := range items {
		if len(items[index].Depends) > 0 {
			hasDependencies = true
			break
		}
	}
	if !hasDependencies {
		// Legacy flat batches may contain duplicate names. They need no DAG
		// advancement (all children are entry tasks), so avoid constructing an
		// ambiguous name index and preserve their original parallel semantics.
		return nil, nil
	}
	byName := make(map[string]*dagItemView, len(items))
	for index := range items {
		byName[items[index].Name] = &items[index]
	}
	// Phase 1: propagate blocked state transitively until stable. A task is
	// blocked when any of its dependencies is failed/cancelled/blocked/not
	// authorized. Marking updates the in-memory snapshot so descendants of a
	// freshly blocked task are blocked in the same pass.
	changed := true
	for changed {
		changed = false
		for index := range items {
			item := &items[index]
			retryInFlight := item.Status == "blocked" && item.AttemptStatus != "blocked"
			if item.Status != "pending" && item.Status != "running" && !retryInFlight {
				continue
			}
			if len(item.Depends) == 0 {
				continue
			}
			anyFailed := false
			for _, depName := range item.Depends {
				dep, ok := byName[depName]
				if !ok {
					anyFailed = true // dangling reference: treat as unsatisfiable
					continue
				}
				switch dep.AttemptStatus {
				case "failed", "cancelled", "blocked", "not_authorized":
					anyFailed = true
				}
			}
			if !anyFailed {
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE delegation_items SET status='blocked'
				WHERE id=? AND status IN ('pending','running')`, item.ID); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE delegation_item_attempts SET status='blocked'
				WHERE item_id=? AND status='queued'`, item.ID); err != nil {
				return nil, err
			}
			item.Status = "blocked"
			item.AttemptStatus = "blocked"
			changed = true
		}
	}
	// Phase 2: collect ready successors. A task is ready when every dependency
	// succeeded and its current attempt's child Run is still queued. A blocked
	// item with a fresh (non-blocked) attempt is unblocked when its
	// dependencies all succeed: a successful dependency retry lifts it.
	var ready []string
	for index := range items {
		item := &items[index]
		retryInFlight := item.Status == "blocked" && item.AttemptStatus != "blocked"
		if item.Status != "pending" && item.Status != "running" && !retryInFlight {
			continue
		}
		if len(item.Depends) == 0 {
			continue // entry tasks are enqueued at creation
		}
		allSettled := true
		for _, depName := range item.Depends {
			dep, ok := byName[depName]
			if !ok || dep.AttemptStatus != "succeeded" {
				allSettled = false
				break
			}
		}
		if allSettled && item.AttemptChild != "" && item.RunStatus == "queued" {
			if retryInFlight {
				// Unblock the frozen substrate: a successful dependency retry
				// lifts this task. The attempt row stays the source of truth.
				if _, err := tx.ExecContext(ctx, `UPDATE delegation_items SET status='running'
					WHERE id=? AND status='blocked'`, item.ID); err != nil {
					return nil, err
				}
				item.Status = "running"
			}
			ready = append(ready, item.AttemptChild)
		}
	}
	return ready, nil
}

// ReadySuccessorRuns returns the delegated child Runs of a task graph whose
// dependencies have all succeeded and which are therefore ready to start. It
// runs advanceDagTx in its own transaction (idempotent) so the coordinator can
// enqueue ready successors after a child settles, including successors whose
// blocked state was lifted by a successful dependency retry.
func (r *RunRepo) ReadySuccessorRuns(ctx context.Context, childRunID string) ([]string, error) {
	var groupID string
	if err := r.DB.QueryRowContext(ctx, `SELECT i.group_id FROM delegation_items i
		JOIN delegation_item_attempts a ON a.item_id=i.id
		WHERE a.child_run_id=?`, childRunID).Scan(&groupID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil // not a delegated child
		}
		return nil, err
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	ready, err := advanceDagTx(ctx, tx, groupID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ready, nil
}

// ReadyChildrenForEnqueue filters a set of delegated child Runs down to those
// whose task dependencies are all satisfied. It is used at materialization
// time (initial delegate_tasks and retry generations) so dependent tasks stay
// queued until their dependencies settle; ReadySuccessorRuns wakes them later.
// Items are resolved through delegation_item_attempts because retry children
// never own the frozen delegation_items.child_run_id column.
func (r *DelegationRepo) ReadyChildrenForEnqueue(ctx context.Context, runIDs []string) ([]string, error) {
	if len(runIDs) == 0 {
		return nil, nil
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	type cachedDagGroup struct {
		items  []dagItemView
		byName map[string]*dagItemView
		byID   map[string]*dagItemView
	}
	groups := make(map[string]*cachedDagGroup)
	ready := make([]string, 0, len(runIDs))
	for _, runID := range runIDs {
		var groupID, itemID string
		if err := tx.QueryRowContext(ctx, `SELECT i.group_id,i.id FROM delegation_items i
			JOIN delegation_item_attempts a ON a.item_id=i.id
			WHERE a.child_run_id=?`, runID).Scan(&groupID, &itemID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				ready = append(ready, runID) // not a delegation child: keep caller semantics
				continue
			}
			return nil, err
		}
		group := groups[groupID]
		if group == nil {
			items, err := loadDagItemsTx(ctx, tx, groupID)
			if err != nil {
				return nil, err
			}
			group = &cachedDagGroup{
				items: items, byName: make(map[string]*dagItemView, len(items)),
				byID: make(map[string]*dagItemView, len(items)),
			}
			for index := range group.items {
				item := &group.items[index]
				group.byName[item.Name] = item
				group.byID[item.ID] = item
			}
			groups[groupID] = group
		}
		current := group.byID[itemID]
		if current == nil {
			ready = append(ready, runID) // defensive: unknown item keeps caller semantics
			continue
		}
		allSettled := true
		for _, depName := range current.Depends {
			dep, ok := group.byName[depName]
			if !ok || dep.AttemptStatus != "succeeded" {
				allSettled = false
				break
			}
		}
		if allSettled {
			ready = append(ready, runID)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ready, nil
}
