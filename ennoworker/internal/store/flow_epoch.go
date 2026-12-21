package store

import (
	"context"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// The orchestrator epoch: the write-authority token, its acquisition, and the SQL
// predicate that enforces it. Split out of agent_flow_runs.go to keep that file
// within its size ceiling.

// terminalFlowStatesSQL is the SQL rendering of the one terminal-state definition
// (domain.TerminalFlowStates), for the same reason terminalRunStatusesSQL exists:
// a query that spells out its own subset drifts from the state machine.
var terminalFlowStatesSQL = domain.FlowStateListSQL(domain.TerminalFlowStates)

// flowEpochGuard renders the orchestrator-epoch predicate for a flow-level write
// and the arguments it binds. The epoch lives on run_agent_flow, so a write to
// another table reaches it through a correlated subquery joining idColumn to the
// flow's run_id (the anchor row in agent_runs shares the flow's id).
//
// A context carrying no epoch is not an orchestrator write and gets no predicate:
// API handlers and migrations keep the authority they already had. The guard is
// enforced here, at the single durable boundary, rather than by caller discipline
// across the dozens of checkpoint writes an orchestrator makes.
func flowEpochGuard(ctx context.Context, table, idColumn string) (string, []any) {
	epoch, ok := domain.OrchestratorEpoch(ctx)
	if !ok {
		return "", nil
	}
	if table == "run_agent_flow" {
		return " AND orchestrator_epoch=?", []any{epoch}
	}
	return " AND EXISTS (SELECT 1 FROM run_agent_flow f WHERE f.run_id=" + table + "." + idColumn +
		" AND f.orchestrator_epoch=?)", []any{epoch}
}

// AcquireOrchestratorEpoch takes ownership of a meta-Run's orchestration and
// returns the number its writes must carry. Taking a number supersedes any
// previous owner, whose next flow-level write then matches no row.
//
// RETURNING is load-bearing: the increment and the read are one statement, so two
// concurrent Starts get two different numbers and each learns its own. A separate
// SELECT could read the other's increment and hand both goroutines the same token.
func (r *AgentFlowRunRepo) AcquireOrchestratorEpoch(ctx context.Context, runID string) (int64, error) {
	var epoch int64
	err := r.DB.QueryRowContext(ctx, `UPDATE run_agent_flow
		SET orchestrator_epoch=orchestrator_epoch+1, updated_at=?
		WHERE run_id=? RETURNING orchestrator_epoch`,
		heroTime(time.Now().UTC()), runID).Scan(&epoch)
	if err != nil {
		return 0, err
	}
	return epoch, nil
}

// OrchestratorEpoch reads the current owner's number so a running orchestrator can
// notice it has been superseded and exit without writing anything.
func (r *AgentFlowRunRepo) OrchestratorEpoch(ctx context.Context, runID string) (int64, error) {
	var epoch int64
	err := r.DB.QueryRowContext(ctx,
		`SELECT orchestrator_epoch FROM run_agent_flow WHERE run_id=?`, runID).Scan(&epoch)
	return epoch, err
}
