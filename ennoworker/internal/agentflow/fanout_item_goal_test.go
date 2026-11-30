package agentflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// overDef: fanOutDef with the scan task expanding over the frozen samples list,
// one {item} binding per instance.
func overDef(min, max int) *domain.FlowDefinition {
	def := fanOutDef(min)
	scan := def.Tasks["scan"]
	scan.Goal = "scan {inputs.target} {item}"
	scan.FanOut = &domain.FlowFanOut{Min: min, Max: max, Over: "samples"}
	def.Tasks["scan"] = scan
	def.Inputs = map[string]domain.FlowPort{
		"target":  {Type: domain.PortTypePath, Required: true},
		"samples": {Type: domain.PortTypeList, Items: domain.PortTypeString},
	}
	return def
}

// overObjectDef: the scan task expands over a list of OBJECT elements, binding
// {item.field} per instance from the declared itemFields.
func overObjectDef(min, max int) *domain.FlowDefinition {
	def := fanOutDef(min)
	scan := def.Tasks["scan"]
	scan.Goal = "scan {item.path} ({item.size})"
	scan.FanOut = &domain.FlowFanOut{Min: min, Max: max, Over: "samples"}
	def.Tasks["scan"] = scan
	def.Inputs = map[string]domain.FlowPort{
		"target": {Type: domain.PortTypePath, Required: true},
		"samples": {Type: domain.PortTypeList, Items: domain.PortTypeObject,
			ItemFields: map[string]domain.FlowPort{
				"path": {Type: domain.PortTypeString},
				"size": {Type: domain.PortTypeInt},
			}},
	}
	return def
}

// freezeSamples rewrites the fake run's frozen inputs the way freeze does:
// inputs and manifest digest together, so the identity check passes. A nil
// samples leaves the input absent.
func freezeSamples(t *testing.T, fake *fakeStore, samples any) {
	t.Helper()
	inputs := map[string]any{"target": "src/main.go"}
	if samples != nil {
		inputs["samples"] = samples
	}
	encoded, err := json.Marshal(map[string]any{"inputs": inputs, "vars": map[string]any{"mode": "fast"}})
	require.NoError(t, err)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.run.InputsJSON = encoded
	fake.run.ManifestDigest, err = ManifestDigest(fake.version.ConfigDigest, encoded)
	require.NoError(t, err)
}

func scanAssignments(children *fakeChildren) map[string][]string {
	rounds := map[string][]string{}
	for _, spec := range children.created {
		if strings.HasPrefix(spec.Handle, "scan-") {
			rounds[spec.Handle] = append(rounds[spec.Handle], spec.Assignment)
		}
	}
	return rounds
}

// N9: each instance's goal is the resolved template with {item} bound to its
// own element, in list order; the node's recorded goal stays the template, and
// the aggregate keeps the same order.
func TestFanOutOverBindsItemPerInstance(t *testing.T) {
	fake, err := newFakeStore(overDef(1, 4))
	require.NoError(t, err)
	freezeSamples(t, fake, []any{"a.go", "b.go", "c.go"})
	children := newFakeChildren()
	for i, file := range []string{"a.go", "b.go", "c.go"} {
		children.results[fmt.Sprintf("scan-%d", i)] = &domain.SubmitResult{
			Status: domain.SubmitCompleted, Payload: json.RawMessage(`{"file":"` + file + `"}`)}
	}
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	rounds := scanAssignments(children)
	require.Len(t, rounds, 3)
	assert.Equal(t, []string{"scan src/main.go a.go"}, rounds["scan-0"])
	assert.Equal(t, []string{"scan src/main.go b.go"}, rounds["scan-1"])
	assert.Equal(t, []string{"scan src/main.go c.go"}, rounds["scan-2"])

	scan := nodesByHandle(t, fake)["scan"]
	assert.Equal(t, "scan src/main.go {item}", scan.GoalText,
		"the node keeps the template; the instance's goal lives on its own child Run")
	assert.Equal(t, TaskGoalDigest("scan {inputs.target} {item}"), scan.GoalDigest,
		"the digest freezes the same template the node records")
	assert.JSONEq(t, `[{"file":"a.go"},{"file":"b.go"},{"file":"c.go"}]`, string(scan.OutputRef))
}

// Object elements: {item.field} binds per instance from the frozen object, in
// list order; the node keeps the unexpanded template and the aggregate keeps the
// order. This is the object-element counterpart of the scalar {item} binding.
func TestFanOutOverObjectElementsBindFieldsPerInstance(t *testing.T) {
	fake, err := newFakeStore(overObjectDef(1, 4))
	require.NoError(t, err)
	freezeSamples(t, fake, []any{
		map[string]any{"path": "a.csv", "size": float64(1)},
		map[string]any{"path": "b.csv", "size": float64(2)},
	})
	children := newFakeChildren()
	for i, file := range []string{"a.csv", "b.csv"} {
		children.results[fmt.Sprintf("scan-%d", i)] = &domain.SubmitResult{
			Status: domain.SubmitCompleted, Payload: json.RawMessage(`{"file":"` + file + `"}`)}
	}
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	rounds := scanAssignments(children)
	require.Len(t, rounds, 2)
	assert.Equal(t, []string{"scan a.csv (1)"}, rounds["scan-0"])
	assert.Equal(t, []string{"scan b.csv (2)"}, rounds["scan-1"])

	scan := nodesByHandle(t, fake)["scan"]
	assert.Equal(t, "scan {item.path} ({item.size})", scan.GoalText,
		"the node keeps the template; each instance's goal lives on its own child Run")
	assert.JSONEq(t, `[{"file":"a.csv"},{"file":"b.csv"}]`, string(scan.OutputRef))
}

// N9 re-dispatch clause: a resume resets the failed node, and "template +
// frozen inputs" is a pure function input - the re-dispatched instance must get
// the same goal on the second round, not just on the first. B2 keeps the
// completed instance's result across the resume, so only the failed instance
// (scan-1) runs again; its two dispatches must be the same work.
func TestFanOutOverRedispatchRepeatsTheSameInstanceGoals(t *testing.T) {
	fake, err := newFakeStore(overDef(2, 4))
	require.NoError(t, err)
	freezeSamples(t, fake, []any{"a.go", "b.go"})
	children := newFakeChildren()
	children.failHandles["scan-1"] = true
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	// Resume: the failed node resets to pending, completed checkpoints and the
	// usage ledger stay (the store's ResumeFlowRun semantics).
	scan := nodesByHandle(t, fake)["scan"]
	require.NoError(t, fake.UpdateNode(context.Background(), "flow-run-1", NodeUpdate{
		TaskIndex: scan.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeFailed},
		SetState: domain.FlowNodePending, ClearErrorCode: true, ClearOutputRef: true,
	}))
	run, err := fake.GetRun(context.Background(), "flow-run-1")
	require.NoError(t, err)
	require.NoError(t, fake.UpdateFlowState(context.Background(), "flow-run-1",
		domain.FlowStatePending, run.TotalTokensUsed, ""))
	children.mu.Lock()
	delete(children.failHandles, "scan-1")
	children.mu.Unlock()

	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	rounds := scanAssignments(children)
	// B2: the completed instance is preserved across the resume (one dispatch);
	// the failed instance is re-dispatched and must get the same goal both times.
	require.Len(t, rounds["scan-0"], 1, "the completed instance is not re-run on resume")
	require.Len(t, rounds["scan-1"], 2, "the failed instance ran on both rounds")
	assert.Equal(t, rounds["scan-1"][0], rounds["scan-1"][1],
		"the same instance re-dispatched must be the same work")
	assert.Equal(t, 1, children.dispatched("producer"), "resume does not replay a completed checkpoint")
}

// The dispatch loop's own expansion guard: a count outside the bounds or a
// value of the wrong shape fails the node with the named code BEFORE any
// instance exists. The freeze gate is the authority, but the loop must not
// trust that it ran (legacy runs, store paths that skip freeze).
func TestFanOutOverExpansionFailureFailsBeforeAnyChild(t *testing.T) {
	cases := []struct {
		name     string
		min, max int
		samples  any
		wantCode string
	}{
		{"above max is not truncated", 1, 2, []any{"a", "b", "c"}, "fan_out_count_out_of_range"},
		{"below min is not padded", 3, 4, []any{"a"}, "fan_out_count_out_of_range"},
		{"empty list with min 1", 1, 4, []any{}, "fan_out_count_out_of_range"},
		{"not a list", 0, 4, "a.go", "fan_out_over_value_not_list"},
		{"object element", 0, 4, []any{map[string]any{"path": "a"}}, "fan_out_item_not_scalar"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, err := newFakeStore(overDef(tc.min, tc.max))
			require.NoError(t, err)
			freezeSamples(t, fake, tc.samples)
			children := newFakeChildren()
			orch := newOrchestrator(fake, children, &fakeEvents{})
			orch.Start(context.Background(), "flow-run-1")
			assert.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

			scan := nodesByHandle(t, fake)["scan"]
			assert.Equal(t, domain.FlowNodeFailed, scan.TerminalState)
			assert.Equal(t, tc.wantCode, scan.ErrorCode)
			assert.Empty(t, scan.ChildRunIDs)
			assert.Zero(t, children.dispatched("scan-0"), "no instance was materialized")
		})
	}
}

// Freeze semantics: the dispatch loop works from the inputs it read at start.
// A rewrite of the frozen payload mid-run must not change the count this run
// admitted - the count that was admitted is the count that runs.
func TestFanOutOverCountIgnoresMidRunInputsRewrite(t *testing.T) {
	fake, err := newFakeStore(overDef(1, 4))
	require.NoError(t, err)
	freezeSamples(t, fake, []any{"a.go", "b.go", "c.go"})
	children := newFakeChildren()
	for _, handle := range []string{"scan-0", "scan-1", "scan-2"} {
		children.blockedHandles[handle] = true
	}
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")

	// Wait for the durable fact: all three instances are recorded on the node.
	var scan *domain.RunAgentFlowNode
	deadline := time.Now().Add(5 * time.Second)
	for {
		scan = nodesByHandle(t, fake)["scan"]
		if len(scan.ChildRunIDs) == 3 {
			break
		}
		require.True(t, time.Now().Before(deadline), "the three instances were never recorded")
		time.Sleep(5 * time.Millisecond)
	}

	freezeSamples(t, fake, []any{"only.go"})
	for _, childID := range scan.ChildRunIDs {
		children.setStatus(childID, domain.RunSucceeded)
	}
	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	scan = nodesByHandle(t, fake)["scan"]
	var aggregate []json.RawMessage
	require.NoError(t, json.Unmarshal(scan.OutputRef, &aggregate))
	assert.Len(t, aggregate, 3, "the run keeps the count it froze, not the rewritten one")
	for _, handle := range []string{"scan-0", "scan-1", "scan-2"} {
		assert.Equal(t, 1, children.dispatched(handle))
	}
}

// The zero-match branch: min 0 plus an empty (or absent) list completes with
// an empty aggregate, zero instances, and the dependents still run.
func TestFanOutOverEmptyListCompletesWithEmptyAggregate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		samples any
	}{
		{"present but empty", []any{}},
		{"absent input", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, err := newFakeStore(overDef(0, 4))
			require.NoError(t, err)
			freezeSamples(t, fake, tc.samples)
			children := newFakeChildren()
			orch := newOrchestrator(fake, children, &fakeEvents{})
			orch.Start(context.Background(), "flow-run-1")
			assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

			scan := nodesByHandle(t, fake)["scan"]
			assert.Equal(t, domain.FlowNodeCompleted, scan.TerminalState)
			assert.JSONEq(t, `[]`, string(scan.OutputRef))
			assert.Empty(t, scan.ChildRunIDs)
			assert.Zero(t, children.dispatched("scan-0"))
			// The flow completing is the observation that the zero-instance
			// fan_out satisfied its dependent (the terminal accept task).
		})
	}
}
