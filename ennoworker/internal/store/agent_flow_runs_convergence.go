package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// Cancel markers and back-edge counters: the durable bookkeeping a recovered
// run needs to continue, split out of agent_flow_runs.go to keep that file
// within its size ceiling.

// SetCancelRequested durably marks a flow run for cancellation. The
// orchestrator poll sees the flag, hard-cancels the active child, and
// terminalizes the meta-Run as cancelled.
func (r *AgentFlowRunRepo) SetCancelRequested(ctx context.Context, runID string) error {
	res, err := r.DB.ExecContext(ctx, `UPDATE run_agent_flow SET cancel_requested=1, updated_at=?
		WHERE run_id=?`, heroTime(time.Now().UTC()), runID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// nullableOrNil returns nil for empty values so SQL COALESCE preserves the
// existing column instead of clearing it with an empty string.
func nullableOrNil(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// GetConvergenceRounds reads the durable per-rule back-edge counters.
func (r *AgentFlowRunRepo) GetConvergenceRounds(ctx context.Context, runID string) (map[string]int, error) {
	var raw string
	if err := r.DB.QueryRowContext(ctx, `SELECT convergence_rounds_json FROM run_agent_flow WHERE run_id=?`,
		runID).Scan(&raw); err != nil {
		return nil, err
	}
	rounds := map[string]int{}
	if err := json.Unmarshal([]byte(raw), &rounds); err != nil {
		return nil, err
	}
	return rounds, nil
}

// SetConvergenceRounds persists the back-edge counters (crash-safe: a
// recovery between back-edges never loses count).
func (r *AgentFlowRunRepo) SetConvergenceRounds(ctx context.Context, runID string, rounds map[string]int) error {
	if rounds == nil {
		rounds = map[string]int{}
	}
	encoded, err := json.Marshal(rounds)
	if err != nil {
		return err
	}
	epochClause, epochArgs := flowEpochGuard(ctx, "run_agent_flow", "run_id")
	args := append([]any{string(encoded), heroTime(time.Now().UTC()), runID}, epochArgs...)
	res, err := r.DB.ExecContext(ctx, `UPDATE run_agent_flow SET convergence_rounds_json=?, updated_at=?
		WHERE run_id=?`+epochClause, args...)
	if err != nil {
		return err
	}
	// A superseded owner's write matches no row. Reporting nil would let the
	// caller carry on as if the counters were durable when nothing was written.
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// CommitConvergenceRound persists the back-edge counters and resets the loop-path
// nodes in ONE transaction. The two used to be separate writes: a crash after the
// resets but before the counter left the loop path pending with the round uncounted
// (a free round on recovery), and a reset error left the counter incremented while
// the path stayed terminal. One commit closes both windows. A superseded owner's
// counter write matches no row and rolls the whole thing back; a node whose CAS lost
// (already reset) is benign and skipped.
func (r *AgentFlowRunRepo) CommitConvergenceRound(ctx context.Context, runID string, rounds map[string]int, resets []NodeUpdate) error {
	if rounds == nil {
		rounds = map[string]int{}
	}
	encoded, err := json.Marshal(rounds)
	if err != nil {
		return err
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	epochClause, epochArgs := flowEpochGuard(ctx, "run_agent_flow", "run_id")
	args := append([]any{string(encoded), heroTime(time.Now().UTC()), runID}, epochArgs...)
	res, err := tx.ExecContext(ctx, `UPDATE run_agent_flow SET convergence_rounds_json=?, updated_at=?
		WHERE run_id=?`+epochClause, args...)
	if err != nil {
		return err
	}
	// A superseded owner's counter write matches no row; rolling back keeps the
	// node resets from landing either.
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	for _, upd := range resets {
		res, err := execNodeUpdate(ctx, tx, runID, upd)
		if err != nil {
			return err
		}
		// A lost CAS means the node is already reset: benign, the same outcome the
		// convergence loop used to read from ErrCheckpointConflict. Any other error
		// rolls the counter back too.
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
	}
	return tx.Commit()
}
