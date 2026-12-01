package agentflow

// Output-schema verification at fold time: a Graph task that declared a
// task-level `outputs` contract has its completed child's payload checked
// against that contract before the checkpoint is written. The schema is a
// floor, not a ceiling: every declared field must exist and match its port
// type, while extra fields the producer added are allowed (a producer adding a
// field must not break a consumer). This file holds the fold side; the shared
// port-value matcher lives in port_value.go and the authoring-side validation
// in validate_outputs.go.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// outputSchemaViolationCode is the node error code of a task whose child ended
// completed with a payload that does not satisfy the task's declared outputs.
// It is a verdict about the product, like acceptanceFailedCode and
// reportContractViolationCode: the checkpoint carries it, the child's payload
// stays as output_ref, it is never retried, and the run loop terminalizes the
// flow only after the in-flight siblings have settled.
const outputSchemaViolationCode = "output_schema_violation"

// outputSchemaViolation checks a completed child's payload against the task's
// declared outputs. It returns nil when the task declares no outputs (the
// additive, zero-breakage case) or the payload satisfies every declared field.
// The payload root must be a JSON object; a non-object root, a missing declared
// field, or a field whose value does not match its port type is a violation.
func outputSchemaViolation(outputs map[string]domain.FlowPort, payload json.RawMessage) error {
	if len(outputs) == 0 {
		return nil
	}
	var root map[string]any
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &root); err != nil {
			return fmt.Errorf("output payload must be a JSON object: %w", err)
		}
	}
	if root == nil {
		return fmt.Errorf("output payload must be a JSON object")
	}
	names := make([]string, 0, len(outputs))
	for name := range outputs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value, present := root[name]
		if !present {
			return fmt.Errorf("output is missing declared field %q", name)
		}
		if reason := PortValueMismatch(outputs[name], value); reason != "" {
			return fmt.Errorf("output field %q: %s", name, reason)
		}
	}
	return nil
}

// foldOutputSchemaViolation records a task whose child ended completed with a
// payload that breaks the task's declared outputs. Like foldReportContractViolation
// it does NOT cancel the in-flight siblings and it keeps the child's payload as
// output_ref: the payload is the evidence of what the child actually returned,
// and a sibling that already finished must not be discarded. For a fan_out task
// the caller passes the violating instance's own payload (not the aggregate), so
// the checkpoint names which instance broke the contract. The run loop
// terminalizes the flow once the in-flight children have settled.
func (o *Orchestrator) foldOutputSchemaViolation(ctx context.Context, runID string,
	node *domain.RunAgentFlowNode, childID string, payload json.RawMessage, violation error) error {
	if err := o.Store.UpdateNode(ctx, runID, NodeUpdate{
		TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeRunning},
		SetState: domain.FlowNodeFailed, ErrorCode: outputSchemaViolationCode, OutputRef: payload,
		ClearWorktree: node.Worktree != nil,
	}); err != nil {
		return err
	}
	o.discardNodeWorktree(ctx, runID, node, outputSchemaViolationCode)
	return o.Events.PublishFlow(ctx, runID, "flow_task_output_schema_violation", map[string]any{
		"flowRunId": runID, "task": node.Handle, "childRunId": childID,
		"reason": outputSchemaViolationCode, "message": violation.Error(), "outputRef": string(payload),
	})
}
