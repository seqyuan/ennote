package agentflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// runFanOutTask executes a read-only fan_out task: one child Run per instance,
// each a separate delegation group; results aggregate by instance order into one
// checkpoint (a JSON array); any instance failure fails the task; usage
// accumulates into the flow budget; cancellation covers every instance.
//
// The instance count comes from the same frozen inputs the freeze gate checked,
// so the count that was admitted is the count that runs.
func (o *Orchestrator) runFanOutTask(ctx context.Context, runID string, flow *domain.RunAgentFlow,
	node *domain.RunAgentFlowNode, def *domain.FlowDefinition, task domain.FlowTask, goal string, inputs map[string]any) error {
	budget := taskBudgetCeiling(node)
	// Claim the node before dispatching (CAS pending/interrupted -> running).
	// The claim precedes the expansion check because failTask's CAS expects
	// running: a plan failure on an unclaimed node would lose its code.
	if err := o.Store.UpdateNode(ctx, runID, NodeUpdate{
		TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending, domain.FlowNodeInterrupted},
		SetState: domain.FlowNodeRunning, GoalText: goal,
	}); err != nil {
		return err
	}
	items, count, err := FanOutExpansion(task, inputs)
	if err != nil {
		o.failTask(ctx, runID, node, string(domain.ErrorCodeOf(err)))
		o.fail(ctx, runID, fmt.Sprintf("fan_out task %q could not plan its instances: %v", node.Handle, err))
		return nil
	}
	childIDs := make([]string, 0, count)
	for i := 0; i < count; i++ {
		if o.isCancelled(ctx, runID) {
			_ = o.cancelRemaining(ctx, runID)
			return nil
		}
		assignment := goal
		if items != nil {
			assignment = ExpandItemGoal(goal, items[i])
		}
		child, err := o.Children.CreateTaskChild(ctx, runID, flow.SessionID, ChildSpec{
			Handle:        fmt.Sprintf("%s-%d", node.Handle, i),
			HeroVersionID: node.HeroVersionID,
			Skills:        frozenSkillRefs(node),
			Assignment:    assignment, Budget: budget,
			HeroDefinitionJSON: node.HeroDefinitionJSON,
		})
		if err != nil {
			code := "fan_out_child_create_failed"
			if errors.Is(err, ErrChildAdmissionRejected) {
				code = "fan_out_admission_rejected"
			}
			o.stopFanOutInstances(ctx, runID, node, childIDs)
			o.failTask(ctx, runID, node, code)
			o.fail(ctx, runID, fmt.Sprintf("fan_out task %q could not start: %v", node.Handle, err))
			return nil
		}
		childIDs = append(childIDs, child.RunID)
		// Record the child BEFORE creating the next one: a cancel that lands in
		// this loop reads the node to learn what to stop, so an id written only
		// after the loop is an id no cancel path can ever stop - a leaked child and
		// a payload claiming a clean stop with zero ids.
		if err := o.Store.UpdateNode(ctx, runID, NodeUpdate{
			TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeRunning},
			SetState: domain.FlowNodeRunning, ChildRunIDs: append([]string(nil), childIDs...), GoalText: goal,
		}); err != nil {
			// childIDs already holds this child, so the stop covers it as well as
			// the instances recorded before it: none of them may outlive the node.
			o.stopFanOutInstances(ctx, runID, node, childIDs)
			o.failTask(ctx, runID, node, "fan_out_child_record_failed")
			o.fail(ctx, runID, fmt.Sprintf("fan_out task %q could not record child %s: %v", node.Handle, child.RunID, err))
			return nil
		}
	}
	for _, childID := range childIDs {
		if o.Enqueue != nil {
			if err := o.Enqueue(ctx, childID, domain.RunClassBatch); err != nil {
				o.fail(ctx, runID, fmt.Sprintf("enqueue fan_out child %s: %v", childID, err))
				return nil
			}
		}
	}
	if err := o.Events.PublishFlow(ctx, runID, "flow_task_started", map[string]any{
		"flowRunId": runID, "task": node.Handle, "childRunIds": childIDs, "fanOut": true,
	}); err != nil {
		o.fail(ctx, runID, "flow_task_started event failed: "+err.Error())
		return nil
	}
	results, statuses := o.waitChildren(ctx, runID, childIDs)
	if o.isCancelled(ctx, runID) {
		return o.cancelRemaining(ctx, runID)
	}
	for _, status := range statuses {
		if status != domain.RunSucceeded {
			code := "task_failed"
			if status == domain.RunCancelled {
				code = "task_cancelled"
			} else if status == domain.RunInterrupted {
				code = "task_interrupted"
			}
			o.failTask(ctx, runID, node, code)
			if node.Optional {
				// Recorded on the node and absorbed: the flow continues, and a
				// dependent of this fan_out task is still schedulable.
				return nil
			}
			o.fail(ctx, runID, fmt.Sprintf("fan_out task %q %s", node.Handle, code))
			return nil
		}
	}
	// Accumulate every instance's usage into the flow ledger FIRST so a
	// budget-exceeded record reflects the actual total consumption across all
	// parallel children (not just the children accounted before the limit).
	budgetLimit := def.Budget.MaxTotalTokens
	total := int64(0)
	for _, childID := range childIDs {
		usage, _ := o.Children.ChildUsage(ctx, childID)
		total, _ = o.Store.AddTokenUsage(ctx, runID, usage.Tokens)
	}
	if budgetLimit > 0 && total > budgetLimit {
		_ = o.Store.UpdateFlowState(ctx, runID, domain.FlowStateBudgetExceeded, total,
			fmt.Sprintf("flow budget exceeded: %d > %d", total, budgetLimit))
		_ = o.Events.PublishFlow(ctx, runID, "flow_budget_exceeded", map[string]any{
			"flowRunId": runID, "used": total, "limit": budgetLimit,
		})
		_ = o.Store.TerminateAnchor(ctx, runID, domain.RunFailed, "budget_exceeded", "flow budget exceeded")
		return nil
	}
	// Aggregate by instance order. A blocked instance is not a product: it is
	// folded in this same order, so the recorded code is deterministic.
	contract := heroReportContractOf(node)
	aggregate := make([]json.RawMessage, 0, len(childIDs))
	for _, childID := range childIDs {
		result := results[childID]
		if o.foldBlockedInstance(ctx, runID, node, result, total) {
			return nil
		}
		payload := json.RawMessage{}
		if result != nil && len(result.Payload) > 0 {
			payload = result.Payload
		} else if result != nil {
			payload, _ = json.Marshal(map[string]any{"summary": result.Summary})
		}
		// Every instance ran the task's Hero, so every instance's report must keep
		// the Hero's contract. The violating instance's own payload is the node's
		// output_ref: the aggregate would hide which instance broke the promise.
		if violation := domain.ValidateReportAgainstContract(result, contract); violation != nil {
			return o.foldReportContractViolation(ctx, runID, node, childID, payload, violation)
		}
		// The schema describes each instance, not the aggregate: every instance's
		// own payload must satisfy the declared outputs. The violating instance's
		// payload is the output_ref, so the checkpoint names which instance broke it.
		if violation := outputSchemaViolation(task.Outputs, payload); violation != nil {
			return o.foldOutputSchemaViolation(ctx, runID, node, childID, payload, violation)
		}
		aggregate = append(aggregate, payload)
	}
	aggregateJSON, _ := json.Marshal(aggregate)
	if err := o.Store.UpdateNode(ctx, runID, NodeUpdate{
		TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeRunning},
		SetState: domain.FlowNodeCompleted, OutputRef: aggregateJSON,
	}); err != nil {
		return err
	}
	return o.Events.PublishFlow(ctx, runID, "flow_task_completed", map[string]any{
		"flowRunId": runID, "task": node.Handle, "outputRef": string(aggregateJSON), "fanOut": true,
	})
}

// waitChildren polls every child Run until all are terminal and honors the
// caller context.
//
// Flow cancellation is NOT handled here: it returns at once with the statuses it
// has read, and runFanOutTask hands the flow to cancelRemaining, which owns the
// stop -> cleanup -> publish sequence for the node's recorded children. A stop
// delivered here as well would write nothing, but it would make the cancel path
// observe already-settled children and report a stop it did not deliver - the
// payload has to name what this flow actually did.
func (o *Orchestrator) waitChildren(ctx context.Context, runID string, childIDs []string) (
	map[string]*domain.SubmitResult, map[string]domain.RunStatus) {
	results := map[string]*domain.SubmitResult{}
	statuses := map[string]domain.RunStatus{}
	pending := make(map[string]bool, len(childIDs))
	for _, id := range childIDs {
		pending[id] = true
	}
	ticker := time.NewTicker(o.PollInterval)
	defer ticker.Stop()
	for len(pending) > 0 {
		select {
		case <-ctx.Done():
			for id := range pending {
				statuses[id] = domain.RunInterrupted
			}
			return results, statuses
		case <-ticker.C:
		}
		for id := range pending {
			status, err := o.Children.ChildRunStatus(ctx, id)
			if err != nil {
				statuses[id] = domain.RunInterrupted
				delete(pending, id)
				continue
			}
			if status.Terminal() {
				statuses[id] = status
				result, _ := o.Children.ChildTerminalResult(ctx, id)
				if result != nil {
					results[id] = result
				}
				delete(pending, id)
				continue
			}
		}
		if o.isCancelled(ctx, runID) {
			// The stop belongs to cancelRemaining (see the comment above).
			return results, statuses
		}
	}
	return results, statuses
}
