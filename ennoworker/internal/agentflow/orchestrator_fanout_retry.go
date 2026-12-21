package agentflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// runFanOutTask executes a read-only fan_out task with per-instance retry: one
// child Run per instance, each a separate delegation group. A failed instance is
// re-dispatched on its own (up to retry.max extra dispatches) while the completed
// instances keep their results and are never re-run or re-billed. The aggregate
// is reassembled by instance order from the completed instances' outputs.
//
// The instance count comes from the same frozen inputs the freeze gate checked,
// so the count that was admitted is the count that runs. The per-instance state
// is persisted on the node (FanOutInstances, indexed by instance ordinal) so a
// cancel reads the latest child set and a resume re-dispatches only the failed
// instances.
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
	items, count, err := FanOutExpansion(task, inputs, def.Inputs[strings.TrimSpace(task.FanOut.Over)])
	if err != nil {
		o.failTask(ctx, runID, node, string(domain.ErrorCodeOf(err)))
		o.fail(ctx, runID, fmt.Sprintf("fan_out task %q could not plan its instances: %v", node.Handle, err))
		return nil
	}
	retryMax := 0
	if task.Retry != nil {
		retryMax = task.Retry.Max
	}
	instances := node.FanOutInstances
	if len(instances) != count {
		// Fresh dispatch: one pending instance per ordinal.
		instances = make([]domain.FlowFanOutInstance, count)
		for i := range instances {
			instances[i].State = domain.FlowNodePending
		}
	} else {
		// Resumed (crash recovery or an explicit resume reset the node): a
		// non-completed instance KEEPS its persisted Attempt, so a crash does not
		// re-grant the automatic retry budget. The dispatch that was running when the
		// crash hit already counted itself (Attempt++ at dispatch), so keeping the
		// count spends it — the same rule the hero path states at its crash reset.
		// The recovery dispatch itself still happens (round 0 below): recovery is not
		// a retry. Completed instances keep their folded output and are never
		// re-dispatched or re-billed.
		for i := range instances {
			if instances[i].State == domain.FlowNodeCompleted {
				continue
			}
			instances[i].State = domain.FlowNodePending
			instances[i].ChildRunID = ""
			instances[i].OutputRef = nil
		}
	}
	if err := o.persistFanOutInstances(ctx, runID, node, instances); err != nil {
		return err
	}

	failCode := "task_failed"
	for round := 0; ; round++ {
		if o.isCancelled(ctx, runID) {
			return o.cancelRemaining(ctx, runID)
		}
		// Round 0 dispatches every unfinished instance once: on a fresh dispatch that
		// is its first attempt, and on a resume it is the RECOVERY dispatch, which is
		// not a retry. Later rounds are automatic retries and spend the persisted
		// budget (Attempt counts dispatches so far, so an instance retries while
		// Attempt <= retryMax). A crash does not re-grant that budget — the hero rule
		// exactly: its dispatch gate never consults Attempts, only its retry gate does.
		var toDispatch []int
		for i := range instances {
			if instances[i].State == domain.FlowNodeCompleted {
				continue
			}
			if round == 0 || instances[i].Attempt <= retryMax {
				toDispatch = append(toDispatch, i)
			}
		}
		if len(toDispatch) == 0 {
			break
		}
		roundChildIDs := make(map[int]string, len(toDispatch))
		roundChildList := make([]string, 0, len(toDispatch))
		for _, i := range toDispatch {
			if o.isCancelled(ctx, runID) {
				return o.cancelRemaining(ctx, runID)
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
				o.stopFanOutInstances(ctx, runID, node, fanOutChildIDs(instances))
				o.failTask(ctx, runID, node, code)
				o.fail(ctx, runID, fmt.Sprintf("fan_out task %q could not start: %v", node.Handle, err))
				return nil
			}
			instances[i].State = domain.FlowNodeRunning
			instances[i].Attempt++
			instances[i].ChildRunID = child.RunID
			instances[i].OutputRef = nil
			roundChildIDs[i] = child.RunID
			roundChildList = append(roundChildList, child.RunID)
			// Record the instance BEFORE creating the next one: a cancel that lands
			// in this loop reads the node to learn what to stop, so an id written
			// only after the loop is an id no cancel path can ever stop.
			if err := o.persistFanOutInstances(ctx, runID, node, instances); err != nil {
				o.stopFanOutInstances(ctx, runID, node, fanOutChildIDs(instances))
				o.failTask(ctx, runID, node, "fan_out_child_record_failed")
				o.fail(ctx, runID, fmt.Sprintf("fan_out task %q could not record child %s: %v", node.Handle, child.RunID, err))
				return nil
			}
		}
		for _, childID := range roundChildList {
			if o.Enqueue != nil {
				if err := o.Enqueue(ctx, childID, domain.RunClassBatch); err != nil {
					o.fail(ctx, runID, fmt.Sprintf("enqueue fan_out child %s: %v", childID, err))
					return nil
				}
			}
		}
		if round == 0 {
			if err := o.Events.PublishFlow(ctx, runID, "flow_task_started", map[string]any{
				"flowRunId": runID, "task": node.Handle, "childRunIds": roundChildList, "fanOut": true,
			}); err != nil {
				o.fail(ctx, runID, "flow_task_started event failed: "+err.Error())
				return nil
			}
		} else {
			_ = o.Events.PublishFlow(ctx, runID, "flow_task_retrying", map[string]any{
				"flowRunId": runID, "task": node.Handle, "reason": failCode, "fanOut": true,
				"dispatchOrdinal": round + 1, "maxDispatches": retryMax + 1,
			})
		}
		results, statuses := o.waitChildren(ctx, runID, roundChildList)
		if o.isCancelled(ctx, runID) {
			return o.cancelRemaining(ctx, runID)
		}
		// Settle this round's instances: succeeded -> completed + payload, anything
		// else -> failed (the retry budget decides whether it runs again). A failed
		// instance whose durable code names a delayable infra condition is collected
		// for a node-level hold below instead of spending its per-instance retry.
		var newlyCompleted []int
		infraKind := ""
		for _, i := range toDispatch {
			childID := roundChildIDs[i]
			status := statuses[childID]
			if status != domain.RunSucceeded {
				instances[i].State = domain.FlowNodeFailed
				switch status {
				case domain.RunCancelled:
					failCode = "task_cancelled"
				case domain.RunInterrupted:
					failCode = "task_interrupted"
				case domain.RunFailed:
					code, _ := o.Children.ChildFailureCode(ctx, childID)
					if kind := infraHoldKind(code); kind != "" {
						// auth_required outranks rate_limited: a credential the user
						// must fix is the more actionable reason to surface.
						if infraKind == "" || kind == infraHoldAuthRequired {
							infraKind = kind
						}
					}
				}
				continue
			}
			instances[i].State = domain.FlowNodeCompleted
			instances[i].OutputRef = fanOutInstancePayload(results[childID])
			newlyCompleted = append(newlyCompleted, i)
		}
		if err := o.persistFanOutInstances(ctx, runID, node, instances); err != nil {
			return err
		}
		// Bill only the instances that completed THIS round: a completed instance
		// from an earlier round (or a resume) was already billed and must not be
		// counted twice. The whole round is billed before the budget check so a
		// budget-exceeded record reflects every instance's consumption.
		budgetLimit := def.Budget.MaxTotalTokens
		total := int64(0)
		if run, err := o.Store.GetRun(ctx, runID); err == nil {
			total = run.TotalTokensUsed
		}
		for _, i := range newlyCompleted {
			billed, err := o.foldChildUsage(ctx, runID, instances[i].ChildRunID)
			if err != nil {
				return err
			}
			total = billed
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
		// A verdict about the product (blocked, report contract, output schema) is
		// terminal and never retried: re-running it without changing the input hides
		// the real problem. Only the newly completed instances are checked; earlier
		// ones already passed.
		contract := heroReportContractOf(node)
		for _, i := range newlyCompleted {
			result := results[instances[i].ChildRunID]
			if o.foldBlockedInstance(ctx, runID, node, result, total) {
				return nil
			}
			if violation := domain.ValidateReportAgainstContract(result, contract); violation != nil {
				return o.foldReportContractViolation(ctx, runID, node, instances[i].ChildRunID, instances[i].OutputRef, violation)
			}
			if violation := outputSchemaViolation(task.Outputs, instances[i].OutputRef); violation != nil {
				return o.foldOutputSchemaViolation(ctx, runID, node, instances[i].ChildRunID, instances[i].OutputRef, violation)
			}
		}
		// An infra failure this round holds the WHOLE node (the product verdicts above
		// already had precedence): the delay reuses the node-level resume_at gate, so
		// the main loop waits and re-dispatches fan_out without spending per-instance
		// retry. Completed instances keep their folded output and billing. A mixed
		// round (one product failure, one infra) holds together and re-dispatches
		// together — the v1 trade-off.
		if infraKind != "" {
			// A delay is not a product failure, so it must not spend the per-instance
			// retry budget. Re-grant it HERE, explicitly: the resume path keeps the
			// persisted count, because a crash must not re-grant it. Leaving the
			// re-grant to the resume path would make every crash a free retry too.
			for i := range instances {
				if instances[i].State != domain.FlowNodeCompleted {
					instances[i].Attempt = 0
				}
			}
			if err := o.persistFanOutInstances(ctx, runID, node, instances); err != nil {
				return err
			}
			node.ChildRunIDs = fanOutChildIDs(instances)
			o.holdTask(ctx, runID, def, node, infraKind, total, nil)
			return nil
		}
	}

	// No instance is dispatchable: either all completed, or the failed ones have
	// exhausted their per-instance budget.
	for i := range instances {
		if instances[i].State != domain.FlowNodeCompleted {
			o.failTask(ctx, runID, node, failCode)
			if node.Optional {
				return nil
			}
			o.fail(ctx, runID, fmt.Sprintf("fan_out task %q %s", node.Handle, failCode))
			return nil
		}
	}
	aggregate := make([]json.RawMessage, 0, len(instances))
	for i := range instances {
		aggregate = append(aggregate, instances[i].OutputRef)
	}
	aggregateJSON, _ := json.Marshal(aggregate)
	if err := o.Store.UpdateNode(ctx, runID, NodeUpdate{
		TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeRunning},
		SetState: domain.FlowNodeCompleted, OutputRef: aggregateJSON,
		FanOutInstances: &instances,
	}); err != nil {
		return err
	}
	return o.Events.PublishFlow(ctx, runID, "flow_task_completed", map[string]any{
		"flowRunId": runID, "task": node.Handle, "outputRef": string(aggregateJSON), "fanOut": true,
	})
}

// persistFanOutInstances writes the per-instance map and the full child id set in
// one CAS, so a cancel or a resume reads the latest instance state and every child
// it must stop. The child id set is rebuilt from the instances (completed ones
// keep their settled child) so cancellation coverage never loses an instance.
func (o *Orchestrator) persistFanOutInstances(ctx context.Context, runID string,
	node *domain.RunAgentFlowNode, instances []domain.FlowFanOutInstance) error {
	return o.Store.UpdateNode(ctx, runID, NodeUpdate{
		TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeRunning},
		SetState: domain.FlowNodeRunning, ChildRunIDs: fanOutChildIDs(instances),
		FanOutInstances: &instances,
	})
}

// fanOutChildIDs collects every instance's current child id in instance order.
func fanOutChildIDs(instances []domain.FlowFanOutInstance) []string {
	ids := make([]string, 0, len(instances))
	for i := range instances {
		if instances[i].ChildRunID != "" {
			ids = append(ids, instances[i].ChildRunID)
		}
	}
	return ids
}

// fanOutInstancePayload is the folded payload of one succeeded instance: its
// report payload, or a summary wrapper when the child returned only a summary.
func fanOutInstancePayload(result *domain.SubmitResult) json.RawMessage {
	if result != nil && len(result.Payload) > 0 {
		return result.Payload
	}
	if result != nil {
		payload, _ := json.Marshal(map[string]any{"summary": result.Summary})
		return payload
	}
	return json.RawMessage{}
}

// reconcileFanOutNode recovers a crashed fan_out node from its persisted
// per-instance state. Completed instances keep their folded output (never re-run
// or re-billed); the children of the rest are stopped and the instances marked
// failed so the ordinary poll re-dispatches them through runFanOutTask within
// their retry budget. When every instance already completed, the aggregate is
// folded directly.
func (o *Orchestrator) reconcileFanOutNode(ctx context.Context, runID string,
	node *domain.RunAgentFlowNode) error {
	instances := node.FanOutInstances
	// Stop the children of every non-completed instance and mark it failed: a
	// crashed process left them running (or never recorded a terminal fact), and
	// none may outlive the reset node. Completed instances' children already
	// settled and keep their results.
	for i := range instances {
		if instances[i].State == domain.FlowNodeCompleted {
			continue
		}
		if instances[i].ChildRunID != "" {
			_ = o.Children.CancelChildRun(ctx, instances[i].ChildRunID)
		}
		instances[i].State = domain.FlowNodeFailed
	}
	allCompleted := true
	for i := range instances {
		if instances[i].State != domain.FlowNodeCompleted {
			allCompleted = false
			break
		}
	}
	if !allCompleted {
		// Reset for re-dispatch, spending the node attempt, but keep the instance
		// map: runFanOutTask re-runs only the failed instances within budget.
		_ = o.Store.UpdateNode(ctx, runID, NodeUpdate{
			TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeRunning},
			SetState: domain.FlowNodeInterrupted, IncrementAttempts: true,
			ChildRunIDs: fanOutChildIDs(instances), FanOutInstances: &instances,
		})
		return nil
	}
	// Every instance completed before the crash: fold the aggregate from the
	// persisted outputs. The instances were contract-checked when they completed,
	// so the aggregate is clean; their usage was already billed.
	aggregate := make([]json.RawMessage, 0, len(instances))
	for i := range instances {
		aggregate = append(aggregate, instances[i].OutputRef)
	}
	output, _ := json.Marshal(aggregate)
	if err := o.Store.UpdateNode(ctx, runID, NodeUpdate{
		TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeRunning},
		SetState: domain.FlowNodeCompleted, OutputRef: output, FanOutInstances: &instances,
	}); err != nil {
		if errors.Is(err, ErrCheckpointConflict) {
			return nil
		}
		return err
	}
	_ = o.Events.PublishFlow(ctx, runID, "flow_task_completed", map[string]any{
		"flowRunId": runID, "task": node.Handle, "outputRef": string(output),
		"childRunIds": fanOutChildIDs(instances), "fanOut": true,
	})
	return nil
}
