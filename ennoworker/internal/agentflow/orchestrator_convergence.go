package agentflow

// The convergence back-edge: a completed `from` node triggers one durable round
// of the loop path, counted per rule, and the flow stops at max_rounds instead of
// spinning. It lives apart from the dispatch loop because a reader following
// "what happens when a loop repeats" should not have to hold the scheduler in
// mind too.

import (
	"context"
	"errors"
	"fmt"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// applyConvergence performs at most one back-edge round per rule per
// invocation: when the rule's from node is completed, the counter is
// incremented durably; if the counter exceeds max_rounds the meta-Run
// terminalizes as convergence_exceeded (never silent success); otherwise the
// loop path (to..from) is reset to pending so the next dispatch re-runs the
// loop. Nodes outside the loop keep their checkpoints.
func (o *Orchestrator) applyConvergence(ctx context.Context, runID string, def *domain.FlowDefinition,
	nodes []*domain.RunAgentFlowNode, total int64) (bool, error) {
	if len(def.Convergence) == 0 {
		return false, nil
	}
	byHandle := make(map[string]*domain.RunAgentFlowNode, len(nodes))
	for i := range nodes {
		byHandle[nodes[i].Handle] = nodes[i]
	}
	rounds, err := o.Store.GetConvergenceRounds(ctx, runID)
	if err != nil {
		return false, err
	}
	if rounds == nil {
		rounds = map[string]int{}
	}
	changed := false
	for _, rule := range def.Convergence {
		fromNode := byHandle[rule.From]
		if fromNode == nil || fromNode.TerminalState != domain.FlowNodeCompleted {
			continue // from has not completed in this round yet
		}
		key := rule.From + "\x00" + rule.To
		rounds[key]++
		changed = true
		if rounds[key] > rule.MaxRounds {
			// Persist the final counter BEFORE terminalizing so a recovery
			// between the two writes never observes a missing counter. If the
			// write fails, surface the error and let the caller fail the flow
			// (degraded terminal state) instead of silently dropping it.
			if err := o.Store.SetConvergenceRounds(ctx, runID, rounds); err != nil {
				return true, err
			}
			reason := fmt.Sprintf("convergence %s->%s exceeded max_rounds %d", rule.From, rule.To, rule.MaxRounds)
			// Same rule as any other failure: the loops that ran are billed, so the
			// ledger travels with the terminal state.
			if err := o.updateFlowStateKeepingUsage(ctx, runID, domain.FlowStateConvergenceExceeded, total, reason); err != nil {
				return true, err
			}
			_ = o.Events.PublishFlow(ctx, runID, "flow_convergence_exceeded", map[string]any{
				"flowRunId": runID, "from": rule.From, "to": rule.To, "rounds": rounds[key],
			})
			_ = o.Store.TerminateAnchor(ctx, runID, domain.RunFailed, "convergence_exceeded", reason)
			return true, nil
		}
		// Back-edge: reset every node on the loop path (to..from) so the next
		// dispatch re-runs the loop; nodes outside the loop keep checkpoints.
		for _, handle := range loopPathNodes(rule.From, rule.To, def) {
			node := byHandle[handle]
			if node == nil || !node.TerminalState.Terminal() {
				continue
			}
			// A reset node must not keep the previous round's verdict; the
			// verdict is part of the checkpoint, not of the frozen specs.
			// The reset must un-record the failure code as well: a node left with
			// error_code=acceptance_failed and a cleared verdict would make the
			// run loop fail a flow whose task is about to be retried.
			if err := o.Store.UpdateNode(ctx, runID, NodeUpdate{
				TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{node.TerminalState},
				SetState: domain.FlowNodePending, AcceptanceVerdict: clearedAcceptanceVerdict(),
				ClearErrorCode: true,
			}); err != nil {
				// A lost CAS means the node is already reset: benign. Any other error
				// must surface. Swallowing it let the round counter advance while the
				// loop path stayed terminal, so the flow spun to convergence_exceeded
				// without ever re-running the loop it was counting.
				if !errors.Is(err, ErrCheckpointConflict) {
					return false, err
				}
			}
		}
	}
	if changed {
		if err := o.Store.SetConvergenceRounds(ctx, runID, rounds); err != nil {
			return false, err
		}
	}
	return changed, nil
}

// loopPathNodes returns the nodes on the declared loop path from 'to' to
// 'from' (inclusive), i.e. every node reachable from 'to' that also reaches
// 'from' in the depends DAG. These are exactly the nodes a back-edge must
// re-run; everything else keeps its checkpoint.
