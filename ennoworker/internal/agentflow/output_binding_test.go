package agentflow

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// provenanceDef has two hero tasks whose alphabetical order disagrees with the
// declared producer, and no terminal, so it ends through the all-completed exit.
// That exit used to bind an unmatched port to the alphabetically-last completed
// task, which here is zzz — not the task the author named.
func provenanceDef(from string) *domain.FlowDefinition {
	return &domain.FlowDefinition{
		SchemaVersion: 1, ID: "provenance",
		Outputs: map[string]domain.FlowPort{"report": {Type: domain.PortTypeString, From: from}},
		Budget:  domain.FlowBudget{MaxTotalTokens: 100000},
		Tasks: map[string]domain.FlowTask{
			"aaa": {Type: domain.FlowTaskHero, Hero: "writer@1", Goal: "produce"},
			"zzz": {Type: domain.FlowTaskHero, Hero: "reader@1", Goal: "review", Depends: []string{"aaa"}},
		},
	}
}

func runProvenance(t *testing.T, def *domain.FlowDefinition) map[string]any {
	t.Helper()
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["aaa"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"producedBy":"aaa"}`)}
	children.results["zzz"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"producedBy":"zzz"}`)}
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	return events.payloadOf("flow_completed")
}

func outputOf(t *testing.T, payload map[string]any, port string) string {
	t.Helper()
	outputs, ok := payload["outputs"].(map[string]any)
	require.True(t, ok, "flow_completed must carry an outputs map")
	value, ok := outputs[port]
	if !ok {
		return ""
	}
	raw, ok := value.(json.RawMessage)
	require.True(t, ok, "output %q must be raw JSON, got %T", port, value)
	return string(raw)
}

// The declared producer wins over alphabetical order. This is the defect D5 exists
// to remove: an auditable output contract must not report another task's work.
func TestFlowOutputBindsItsDeclaredProducer(t *testing.T) {
	payload := runProvenance(t, provenanceDef("aaa"))
	assert.JSONEq(t, `{"producedBy":"aaa"}`, outputOf(t, payload, "report"))
}

// A port named after its producing task needs no `from`: the name is the binding.
func TestFlowOutputBindsByNameWhenNoFromIsDeclared(t *testing.T) {
	def := provenanceDef("")
	def.Outputs = map[string]domain.FlowPort{"aaa": {Type: domain.PortTypeString}}
	payload := runProvenance(t, def)
	assert.JSONEq(t, `{"producedBy":"aaa"}`, outputOf(t, payload, "aaa"))
}

// An optional producer that failed submits nothing, so its port is absent. The flow
// still completes — that is what `optional` is for — and the port is NOT filled from
// another task, which is the substitution this change removes.
func TestUnproducedOutputIsOmittedNotSubstituted(t *testing.T) {
	def := provenanceDef("aaa")
	def.Tasks["aaa"] = domain.FlowTask{Type: domain.FlowTaskHero, Hero: "writer@1",
		Goal: "produce", Optional: true}
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["aaa"] = true
	children.results["zzz"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"producedBy":"zzz"}`)}
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	assert.Empty(t, outputOf(t, events.payloadOf("flow_completed"), "report"),
		"a port whose producer submitted nothing must be absent, not another task's output")
}

// --- publish validation ---

func codes(result *ValidationResult) []string {
	out := make([]string, 0, len(result.Diagnostics))
	for _, d := range result.Diagnostics {
		out = append(out, d.Code)
	}
	return out
}

func TestValidationRejectsAnUnknownOutputProducer(t *testing.T) {
	def := parseValid(t)
	def.Outputs["decision"] = domain.FlowPort{Type: domain.PortTypeString, From: "nope"}
	result := validator().Validate(context.Background(), def)
	assert.False(t, result.Valid)
	assert.Contains(t, codes(result), "flow_output_producer_unknown")
}

func TestValidationRejectsAProducerThatSubmitsNoOutput(t *testing.T) {
	def := parseValid(t)
	// `decision` is a check task: it submits a verdict, never an output.
	def.Outputs["decision"] = domain.FlowPort{Type: domain.PortTypeString, From: "decision"}
	result := validator().Validate(context.Background(), def)
	assert.False(t, result.Valid)
	assert.Contains(t, codes(result), "flow_output_producer_no_output")
}

func TestValidationRejectsAPortWithNoDeterminableProducer(t *testing.T) {
	def := parseValid(t)
	def.Outputs["orphan"] = domain.FlowPort{Type: domain.PortTypeString}
	result := validator().Validate(context.Background(), def)
	assert.False(t, result.Valid)
	assert.Contains(t, codes(result), "flow_output_producer_unknown")
}

func TestValidationAcceptsAnExplicitProducer(t *testing.T) {
	def := parseValid(t)
	def.Outputs["decision"] = domain.FlowPort{Type: domain.PortTypeString, From: "reviewer"}
	result := validator().Validate(context.Background(), def)
	assert.True(t, result.Valid, "%v", result.Diagnostics)
}

// branchGateDef is branchFlowDef with a gate command the test validator's
// allowlist accepts; the branch shape is what these tests exercise, not the shell.
func branchGateDef() *domain.FlowDefinition {
	def := branchFlowDef()
	gate := def.Tasks["gate"]
	gate.Command = "go test ./..."
	def.Tasks["gate"] = gate
	return def
}

// A branch flow binds the same port to a different task on each branch, so the
// producer is declared on the terminal, not on the port. branchFlowDef already has
// the gate that makes its two terminals mutually exclusive.
func TestValidationAcceptsPerTerminalProducers(t *testing.T) {
	def := branchGateDef()
	acceptPass := def.Tasks["acceptPass"]
	acceptPass.Terminal.From = "passWork"
	def.Tasks["acceptPass"] = acceptPass
	acceptFail := def.Tasks["acceptFail"]
	acceptFail.Terminal.From = "failWork"
	def.Tasks["acceptFail"] = acceptFail
	result := validator().Validate(context.Background(), def)
	assert.True(t, result.Valid, "%v", result.Diagnostics)
}

// Without a declaration the same branch flow is ambiguous only where it really is:
// each terminal here has a sole dependency, so the binding stays determinable.
func TestValidationAcceptsSoleDependencyAsProducer(t *testing.T) {
	result := validator().Validate(context.Background(), branchGateDef())
	assert.True(t, result.Valid, "%v", result.Diagnostics)
}

func TestValidationRejectsFromOnAnInputPort(t *testing.T) {
	def := parseValid(t)
	def.Inputs["target"] = domain.FlowPort{Type: domain.PortTypePath, Required: true, From: "producer"}
	result := validator().Validate(context.Background(), def)
	assert.False(t, result.Valid)
	assert.Contains(t, codes(result), "port_from_not_supported")
}
