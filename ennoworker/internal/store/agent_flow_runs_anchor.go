package store

import (
	"context"
	"fmt"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// The anchor run's lifecycle, split out of agent_flow_runs.go to keep that file
// within its size ceiling. The anchor is the orchestration vehicle for a meta-Run,
// not an agent loop run: it shares the flow's id and follows the flow's state.

// SetAnchorRunning restores the anchor run to 'running' after crash recovery
// (RecoverActive interrupts it on restart) or after a resume from a
// cancelled/failed terminal state. Only a completed anchor is excluded: a
// resumed flow must be able to dispatch new children through the delegation
// substrate, which requires a running parent.
//
// That `<> 'succeeded'` guard cannot be tightened to "not terminal" without
// breaking resume. The epoch is what stops a SUPERSEDED orchestrator doing the
// same resurrection: only the flow's current owner may wake its anchor.
//
// Zero matched rows stays a nil error, as before: an anchor that already succeeded
// is a no-op, not a failure the caller should turn into a flow_failed event.
func (r *AgentFlowRunRepo) SetAnchorRunning(ctx context.Context, runID string) error {
	epochClause, epochArgs := flowEpochGuard(ctx, "agent_runs", "id")
	args := append([]any{runID}, epochArgs...)
	_, err := r.DB.ExecContext(ctx, `UPDATE agent_runs SET status='running', error_code=NULL, error_message=NULL
		WHERE id=? AND status <> 'succeeded'`+epochClause, args...)
	return err
}

// TerminateAnchor ends the anchor run after a terminal flow state. The anchor
// is the orchestration vehicle, not an agent loop run, so we record the
// terminal state directly and leave the delegation history intact. The anchor
// turn follows the run state.
func (r *AgentFlowRunRepo) TerminateAnchor(ctx context.Context, runID string, status domain.RunStatus, code, message string) error {
	if status != domain.RunSucceeded && status != domain.RunFailed && status != domain.RunCancelled {
		return fmt.Errorf("invalid anchor terminal status %s", status)
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE agent_runs SET status=?, error_code=?, error_message=?,
		finished_at=? WHERE id=? AND status NOT IN `+terminalRunStatusesSQL+``,
		status, code, message, heroTime(time.Now().UTC()), runID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil // already terminal
	}
	turnStatus := "succeeded"
	if status != domain.RunSucceeded {
		turnStatus = "failed"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE turns SET status=?, updated_at=?
		WHERE id=(SELECT turn_id FROM agent_runs WHERE id=?)`, turnStatus, heroTime(time.Now().UTC()), runID); err != nil {
		return err
	}
	return tx.Commit()
}
