package agentflow

// Output-schema enforcement at fold time: a Graph task that declared a
// task-level `outputs` contract has its completed child's payload checked
// against it before the checkpoint is written. The verdict is the node's own
// error_code (output_schema_violation), the child's payload stays as output_ref,
// it is never retried, and the flow terminalizes only after the in-flight
// siblings settle — the same settlement path acceptance and the report contract
// use. The cancel path is deliberately exempt.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// outputSchemaDef is the three-task fixture with a declared outputs contract on
// the producer, so a violating payload is observable on the hero fold path.
func outputSchemaDef(outputs map[string]domain.FlowPort) *domain.FlowDefinition {
	def := threeTaskDef()
	task := def.Tasks["producer"]
	task.Outputs = outputs
	def.Tasks["producer"] = task
	return def
}

// Each way a payload can break the schema fails its own task with
// output_schema_violation, keeps the child's payload as output_ref, is never
// retried, and stops the flow before the dependent dispatches.
func TestOutputSchemaViolationHeroPath(t *testing.T) {
	cases := []struct {
		name    string
		outputs map[string]domain.FlowPort
		payload string
		message string
	}{
		{"missing declared field", map[string]domain.FlowPort{"report": {Type: domain.PortTypeString}},
			`{"changedFiles":["a.go"]}`, `missing declared field "report"`},
		{"wrong field type", map[string]domain.FlowPort{"changedFiles": {Type: domain.PortTypeString}},
			`{"changedFiles":["a.go"]}`, `output field "changedFiles"`},
		{"non-object root", map[string]domain.FlowPort{"x": {Type: domain.PortTypeString}},
			`["a.go"]`, "must be a JSON object"},
		{"null root", map[string]domain.FlowPort{"x": {Type: domain.PortTypeString}},
			`null`, "must be a JSON object"},
		{"fractional int", map[string]domain.FlowPort{"n": {Type: domain.PortTypeInt}},
			`{"n":3.5}`, "expected int"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, err := newFakeStore(outputSchemaDef(tc.outputs))
			require.NoError(t, err)
			children := newFakeChildren()
			children.results["producer"] = &domain.SubmitResult{
				Status: domain.SubmitCompleted, Summary: "done", Payload: json.RawMessage(tc.payload),
			}
			events := &fakeEvents{}
			orch := newOrchestrator(fake, children, events)
			orch.Start(context.Background(), "flow-run-1")
			require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

			producer := nodesByHandle(t, fake)["producer"]
			assert.Equal(t, domain.FlowNodeFailed, producer.TerminalState)
			assert.Equal(t, "output_schema_violation", producer.ErrorCode)
			assert.JSONEq(t, tc.payload, string(producer.OutputRef), "the child's payload is the evidence")
			assert.Equal(t, 0, producer.Attempts, "a verdict about the product is never retried")
			assert.Equal(t, 1, countHandle(children, "producer"))
			assert.Equal(t, 0, countHandle(children, "reviewer"), "the flow stops before the dependent dispatches")
			assert.Nil(t, producer.AcceptanceVerdict, "a schema verdict is not an acceptance verdict")

			payload := events.payloadOf("flow_task_output_schema_violation")
			require.NotNil(t, payload)
			assert.Equal(t, "output_schema_violation", payload["reason"])
			assert.Contains(t, payload["message"], tc.message)
			assert.Contains(t, events.types(), "flow_failed")
			assert.NotContains(t, events.types(), "flow_completed")

			run, err := fake.GetRun(context.Background(), "flow-run-1")
			require.NoError(t, err)
			assert.Greater(t, run.TotalTokensUsed, int64(0), "a failed flow must not report zero usage")
			assert.Contains(t, run.TerminalReason, "output_schema_violation")
		})
	}
}

// The schema is a floor: a declared field that is present and matching passes,
// and an extra field the producer added is allowed (additive, zero breakage).
func TestOutputSchemaCompliantAndAdditive(t *testing.T) {
	fake, err := newFakeStore(outputSchemaDef(map[string]domain.FlowPort{
		"changedFiles": {Type: domain.PortTypeList, Items: domain.PortTypeString},
	}))
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["producer"] = &domain.SubmitResult{
		Status: domain.SubmitCompleted, Summary: "done",
		Payload: json.RawMessage(`{"changedFiles":["a.go"],"extra":"allowed"}`),
	}
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	producer := nodesByHandle(t, fake)["producer"]
	assert.Equal(t, domain.FlowNodeCompleted, producer.TerminalState)
	assert.Empty(t, producer.ErrorCode)
	assert.NotContains(t, events.types(), "flow_task_output_schema_violation")
}

// A task that declares no outputs keeps exactly its previous fold, whatever the
// payload shape: the schema gate is skipped entirely.
func TestOutputSchemaUndeclaredIsUnchanged(t *testing.T) {
	fake, err := newFakeStore(threeTaskDef())
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["producer"] = &domain.SubmitResult{
		Status: domain.SubmitCompleted, Summary: "done", Payload: json.RawMessage(`{"changedFiles":["a.go"],"anything":"goes"}`),
	}
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	assert.NotContains(t, events.types(), "flow_task_output_schema_violation")
}

// A task may declare both outputs and acceptance. The schema is checked first:
// a payload that breaks it is never evaluated against the acceptance clause.
func TestOutputSchemaCheckedBeforeAcceptance(t *testing.T) {
	def := outputSchemaDef(map[string]domain.FlowPort{"report": {Type: domain.PortTypeString}})
	task := def.Tasks["producer"]
	task.Acceptance = []domain.FlowAcceptance{{File: "outputs/qc.csv", Check: "non-empty"}}
	def.Tasks["producer"] = task
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	// Missing "report" breaks the schema; the acceptance file is absent too, so
	// acceptance would also fail — the schema verdict must be the one recorded.
	children.results["producer"] = &domain.SubmitResult{
		Status: domain.SubmitCompleted, Summary: "done", Payload: json.RawMessage(`{"changedFiles":["a.go"]}`),
	}
	events := &fakeEvents{}
	orch := acceptanceOrchestrator(t, fake, children, events, newFakeEvidence())
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	producer := nodesByHandle(t, fake)["producer"]
	assert.Equal(t, "output_schema_violation", producer.ErrorCode, "the schema verdict wins over acceptance")
	assert.Nil(t, producer.AcceptanceVerdict, "acceptance is never evaluated against a schema-breaking payload")
	assert.NotContains(t, events.types(), "flow_task_acceptance_failed")
	assert.Contains(t, events.types(), "flow_task_output_schema_violation")
}

// When the payload satisfies the schema, the acceptance clause still runs and
// its verdict is written in the same checkpoint — the gate did not swallow it.
func TestOutputSchemaPassThenAcceptanceRuns(t *testing.T) {
	def := outputSchemaDef(map[string]domain.FlowPort{
		"changedFiles": {Type: domain.PortTypeList, Items: domain.PortTypeString},
	})
	task := def.Tasks["producer"]
	task.Acceptance = []domain.FlowAcceptance{{File: "outputs/qc.csv", Check: "non-empty"}}
	def.Tasks["producer"] = task
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["producer"] = &domain.SubmitResult{
		Status: domain.SubmitCompleted, Summary: "done", Payload: json.RawMessage(`{"changedFiles":["a.go"]}`),
	}
	events := &fakeEvents{}
	evidence := newFakeEvidence()
	evidence.files["outputs/qc.csv"] = AcceptanceFile{Size: 12, Regular: true}
	evidence.contents["outputs/qc.csv"] = "sample,reads\ns1,10\n"
	orch := acceptanceOrchestrator(t, fake, children, events, evidence)
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	producer := nodesByHandle(t, fake)["producer"]
	assert.Equal(t, domain.FlowNodeCompleted, producer.TerminalState)
	assert.Equal(t, domain.AcceptanceHolds, decodeVerdict(t, producer).Result)
	assert.NotContains(t, events.types(), "flow_task_output_schema_violation")
}

// A crash between the child's success and the fold must not record a
// schema-breaking payload as a completed checkpoint: recovery applies the same
// verdict from the same frozen definition.
func TestOutputSchemaViolationOnCrashRecovery(t *testing.T) {
	fake, err := newFakeStore(outputSchemaDef(map[string]domain.FlowPort{"report": {Type: domain.PortTypeString}}))
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["producer"] = &domain.SubmitResult{
		Status: domain.SubmitCompleted, Summary: "done", Payload: json.RawMessage(`{"changedFiles":["a.go"]}`),
	}
	children.status["child-producer"] = domain.RunSucceeded
	for _, node := range fake.nodes {
		if node.Handle == "producer" {
			node.TerminalState = domain.FlowNodeRunning
			node.ChildRunID = "child-producer"
		}
	}
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	producer := nodesByHandle(t, fake)["producer"]
	assert.Equal(t, domain.FlowNodeFailed, producer.TerminalState)
	assert.Equal(t, "output_schema_violation", producer.ErrorCode)
	assert.JSONEq(t, `{"changedFiles":["a.go"]}`, string(producer.OutputRef))
	assert.Contains(t, events.types(), "flow_task_output_schema_violation")
	assert.Equal(t, 0, countHandle(children, "reviewer"), "recovery must not dispatch the rest of the graph")
}

// fan_out validates each instance against the schema, not the aggregate. The
// violating instance's own payload is the output_ref, so the checkpoint names
// which instance broke the contract.
func TestOutputSchemaViolationFanOutPerInstance(t *testing.T) {
	def := fanOutDef(2)
	scan := def.Tasks["scan"]
	scan.Outputs = map[string]domain.FlowPort{"file": {Type: domain.PortTypeString}}
	def.Tasks["scan"] = scan
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["scan-0"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"file":"a.go"}`)}
	children.results["scan-1"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"wrong":"b.go"}`)}
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	scanNode := nodesByHandle(t, fake)["scan"]
	assert.Equal(t, domain.FlowNodeFailed, scanNode.TerminalState)
	assert.Equal(t, "output_schema_violation", scanNode.ErrorCode)
	assert.JSONEq(t, `{"wrong":"b.go"}`, string(scanNode.OutputRef),
		"the violating instance's own payload, not the aggregate")
	assert.Contains(t, events.types(), "flow_task_output_schema_violation")
}

// When every instance satisfies the schema, the aggregate array completes: the
// array itself is not schema-checked (the schema describes each instance).
func TestOutputSchemaFanOutAggregateCompletes(t *testing.T) {
	def := fanOutDef(2)
	scan := def.Tasks["scan"]
	scan.Outputs = map[string]domain.FlowPort{"file": {Type: domain.PortTypeString}}
	def.Tasks["scan"] = scan
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["scan-0"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"file":"a.go"}`)}
	children.results["scan-1"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"file":"b.go"}`)}
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	scanNode := nodesByHandle(t, fake)["scan"]
	assert.Equal(t, domain.FlowNodeCompleted, scanNode.TerminalState)
	assert.JSONEq(t, `[{"file":"a.go"},{"file":"b.go"}]`, string(scanNode.OutputRef),
		"the aggregate array is not itself a violation")
	assert.NotContains(t, events.types(), "flow_task_output_schema_violation")
}

// The cancel path is deliberately exempt: a child that succeeded before the
// user stopped the flow is recorded as the completed result it is, even when its
// payload breaks the declared outputs. The schema gate exists to stop a bad
// product flowing downstream; a cancelled flow has no downstream.
func TestOutputSchemaExemptOnCancelPath(t *testing.T) {
	fake, err := newFakeStore(outputSchemaDef(map[string]domain.FlowPort{"report": {Type: domain.PortTypeString}}))
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["producer"] = &domain.SubmitResult{
		Status: domain.SubmitCompleted, Payload: json.RawMessage(`{"changedFiles":["done.go"]}`),
	}
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)

	producer := nodesByHandle(t, fake)["producer"]
	require.NoError(t, fake.UpdateNode(context.Background(), "flow-run-1", NodeUpdate{
		TaskIndex: producer.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeRunning, ChildRunID: "child-producer",
	}))
	children.status["child-producer"] = domain.RunSucceeded
	children.usage["producer"] = domain.RunBudgetUsage{Tokens: 1000}

	require.NoError(t, orch.cancelRemaining(context.Background(), "flow-run-1"))

	nodes := nodesByHandle(t, fake)
	assert.Equal(t, domain.FlowNodeCompleted, nodes["producer"].TerminalState,
		"the cancel path records the result, not a schema verdict")
	assert.Empty(t, nodes["producer"].ErrorCode)
	assert.JSONEq(t, `{"changedFiles":["done.go"]}`, string(nodes["producer"].OutputRef))
	assert.NotContains(t, events.types(), "flow_task_output_schema_violation")

	run, err := fake.GetRun(context.Background(), "flow-run-1")
	require.NoError(t, err)
	assert.Equal(t, domain.FlowStateCancelled, run.State)
	assert.Equal(t, int64(1000), run.TotalTokensUsed, "the settled child's usage is in the ledger")
}
