package agentflow

// Writing the meta-Run's terminal state. Every path that ends a flow — success,
// failure, budget, cancellation — comes through here, so the token ledger has one
// place where it can be lost and one place that keeps it.

import (
	"context"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// fail ends the flow as failed and keeps the token ledger it already spent.
//
// It used to write 0, so a flow that ran tasks and then failed — an unresolvable
// goal, a dispatch error, a crashed recovery — read as if it had consumed
// nothing. That is the opposite of what an auditable ledger is for, so the total
// is read from the run and handed to the one path that writes it back.
func (o *Orchestrator) fail(ctx context.Context, runID, reason string) {
	total := int64(0)
	if run, err := o.Store.GetRun(ctx, runID); err == nil {
		total = run.TotalTokensUsed
	}
	o.failKeepingUsage(ctx, runID, total, reason)
}

// failKeepingUsage fails the flow while preserving the token ledger it already
// accumulated. A flow that runs tasks and then fails must not look like it
// consumed nothing: the failure is reported, the spend is not.
func (o *Orchestrator) failKeepingUsage(ctx context.Context, runID string, total int64, reason string) {
	_ = o.updateFlowStateKeepingUsage(ctx, runID, domain.FlowStateFailed, total, reason)
	_ = o.Events.PublishFlow(ctx, runID, "flow_failed", map[string]any{"flowRunId": runID, "reason": reason})
	_ = o.Store.TerminateAnchor(ctx, runID, domain.RunFailed, "flow_failed", reason)
}

// updateFlowStateKeepingUsage writes a terminal state with a ledger total that
// never loses an increment recorded after the caller's snapshot: several
// settlements add usage through AddTokenUsage (which is a read-modify-write of
// its own) before the total is written back, so the durable column can already be
// ahead. The larger of the two wins; writing the snapshot back would clobber the
// other writer's tokens.
func (o *Orchestrator) updateFlowStateKeepingUsage(ctx context.Context, runID string,
	state domain.FlowState, total int64, reason string) error {
	if run, err := o.Store.GetRun(ctx, runID); err == nil && run.TotalTokensUsed > total {
		total = run.TotalTokensUsed
	}
	return o.Store.UpdateFlowState(ctx, runID, state, total, reason)
}
