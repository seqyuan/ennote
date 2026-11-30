package agentflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// routeFlowDef: a hero router branches on the producer's declared kind output to
// branchA (eq "a") or branchB (fallback); each branch ends in its own terminal.
// The two terminals are separated only by the route.
func routeFlowDef() *domain.FlowDefinition {
	return &domain.FlowDefinition{
		SchemaVersion: 1, ID: "route",
		Outputs: map[string]domain.FlowPort{"report": {Type: domain.PortTypeString}},
		Budget:  domain.FlowBudget{MaxTotalTokens: 100000},
		Tasks: map[string]domain.FlowTask{
			"producer": {Type: domain.FlowTaskHero, Hero: "writer@1", Goal: "produce",
				Budget:  &domain.FlowTaskBudget{Tokens: 1000},
				Outputs: map[string]domain.FlowPort{"kind": {Type: domain.PortTypeString}}},
			"router": {Type: domain.FlowTaskHero, Hero: "reader@1", Goal: "route", Depends: []string{"producer"},
				Budget: &domain.FlowTaskBudget{Tokens: 1000},
				Route: []domain.FlowRouteEntry{
					{When: &domain.FlowRouteWhen{Task: "producer", Field: "kind", Op: domain.RouteOpEq, Value: "a"}, To: "branchA"},
					{To: "branchB"},
				}},
			"branchA": {Type: domain.FlowTaskHero, Hero: "reader@1", Goal: "a", Depends: []string{"router"},
				Budget: &domain.FlowTaskBudget{Tokens: 1000}},
			"branchB": {Type: domain.FlowTaskHero, Hero: "reader@1", Goal: "b", Depends: []string{"router"},
				Budget: &domain.FlowTaskBudget{Tokens: 1000}},
			"acceptA": {Type: domain.FlowTaskHero, Depends: []string{"branchA"},
				Terminal: &domain.FlowTerminal{Status: "success", Output: "report"}},
			"acceptB": {Type: domain.FlowTaskHero, Depends: []string{"branchB"},
				Terminal: &domain.FlowTerminal{Status: "success", Output: "report"}},
		},
	}
}

func runRouteFlow(t *testing.T, producerPayload string) (*fakeStore, *fakeChildren) {
	t.Helper()
	fake, err := newFakeStore(routeFlowDef())
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["producer"] = &domain.SubmitResult{
		Status: domain.SubmitCompleted, Summary: "done", Payload: json.RawMessage(producerPayload),
	}
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	return fake, children
}

func dispatchedHandles(children *fakeChildren) []string {
	var handles []string
	for _, spec := range children.created {
		handles = append(handles, spec.Handle)
	}
	return handles
}

// A matching predicate dispatches its target and never the other branch.
func TestRouteRuntimeSelectsMatchingBranch(t *testing.T) {
	_, children := runRouteFlow(t, `{"kind":"a"}`)
	assert.Equal(t, []string{"producer", "router", "branchA"}, dispatchedHandles(children))
	assert.Equal(t, 0, children.dispatched("branchB"))
}

// No predicate matches -> the unique fallback branch runs.
func TestRouteRuntimeFallbackBranch(t *testing.T) {
	_, children := runRouteFlow(t, `{"kind":"z"}`)
	assert.Equal(t, []string{"producer", "router", "branchB"}, dispatchedHandles(children))
	assert.Equal(t, 0, children.dispatched("branchA"))
}

// The unselected branch and everything downstream of it stay pending: the
// cascade skip propagates through depends, and the flow completes through the
// selected branch's terminal.
func TestRouteRuntimeCascadeSkipsUnselectedBranch(t *testing.T) {
	fake, _ := runRouteFlow(t, `{"kind":"a"}`)
	byHandle := nodesByHandle(t, fake)
	assert.Equal(t, domain.FlowNodeCompleted, byHandle["branchA"].TerminalState)
	assert.Equal(t, domain.FlowNodePending, byHandle["branchB"].TerminalState,
		"the unselected branch is never dispatched")
	assert.Equal(t, domain.FlowNodePending, byHandle["acceptB"].TerminalState,
		"the unselected branch's terminal stays pending too")
}

// Recovery re-evaluates the same route from the recorded checkpoints: the router
// is not re-run, and only the selected branch is dispatched after the crash.
func TestRouteRuntimeRecoveryReplaysSameRoute(t *testing.T) {
	fake, err := newFakeStore(routeFlowDef())
	require.NoError(t, err)
	indexOf := map[string]int{}
	for _, node := range fake.nodes {
		indexOf[node.Handle] = node.TaskIndex
	}
	for _, seed := range []struct {
		handle  string
		payload string
	}{
		{"producer", `{"kind":"a"}`},
		{"router", `{"changedFiles":["a.go"]}`},
	} {
		require.NoError(t, fake.UpdateNode(context.Background(), "flow-run-1", NodeUpdate{
			TaskIndex: indexOf[seed.handle], ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
			SetState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(seed.payload),
		}))
	}
	fake.mu.Lock()
	fake.run.State = domain.FlowStateRunning
	fake.mu.Unlock()

	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Recover(context.Background(), []string{"flow-run-1"})
	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	assert.Equal(t, []string{"branchA"}, dispatchedHandles(children),
		"producer and router checkpoints were folded; only the selected branch runs")
}

// evalRouteWhen covers every op, type mismatches, missing fields, and a
// non-object payload — each non-match falls through deterministically.
func TestRoutePredicateOps(t *testing.T) {
	nodes := map[string]*domain.RunAgentFlowNode{
		"p": {Handle: "p", TerminalState: domain.FlowNodeCompleted,
			OutputRef: json.RawMessage(`{"s":"hello world","n":5,"b":true}`)},
	}
	cases := []struct {
		name  string
		field string
		op    string
		value any
		want  bool
	}{
		{"eq string match", "s", domain.RouteOpEq, "hello world", true},
		{"eq string mismatch", "s", domain.RouteOpEq, "other", false},
		{"neq string", "s", domain.RouteOpNeq, "other", true},
		{"contains substring", "s", domain.RouteOpContains, "world", true},
		{"contains absent", "s", domain.RouteOpContains, "xyz", false},
		{"regex match", "s", domain.RouteOpRegex, "^hello", true},
		{"regex no match", "s", domain.RouteOpRegex, "^world", false},
		{"gt true", "n", domain.RouteOpGt, 3, true},
		{"gt false", "n", domain.RouteOpGt, 5, false},
		{"lt true", "n", domain.RouteOpLt, 9, true},
		{"eq number cross int/float", "n", domain.RouteOpEq, 5.0, true},
		{"eq bool", "b", domain.RouteOpEq, true, true},
		{"missing field", "absent", domain.RouteOpEq, "x", false},
		{"gt on a string is a type mismatch", "s", domain.RouteOpGt, 3, false},
		{"contains on a number is a type mismatch", "n", domain.RouteOpContains, "5", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			when := &domain.FlowRouteWhen{Task: "p", Field: tc.field, Op: tc.op, Value: tc.value}
			assert.Equal(t, tc.want, evalRouteWhen(when, nodes))
		})
	}
}

func TestRoutePredicateNonObjectPayload(t *testing.T) {
	nodes := map[string]*domain.RunAgentFlowNode{
		"p": {Handle: "p", TerminalState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(`["a"]`)},
	}
	when := &domain.FlowRouteWhen{Task: "p", Field: "s", Op: domain.RouteOpEq, Value: "a"}
	assert.False(t, evalRouteWhen(when, nodes), "a non-object payload cannot supply a field")
}

func TestRoutePredicateOverlongInputDoesNotMatch(t *testing.T) {
	long := strings.Repeat("a", maxRouteInputLen+1)
	payload, err := json.Marshal(map[string]any{"s": long})
	require.NoError(t, err)
	nodes := map[string]*domain.RunAgentFlowNode{
		"p": {Handle: "p", TerminalState: domain.FlowNodeCompleted, OutputRef: payload},
	}
	assert.False(t, evalRouteWhen(&domain.FlowRouteWhen{Task: "p", Field: "s", Op: domain.RouteOpContains, Value: "a"}, nodes))
	assert.False(t, evalRouteWhen(&domain.FlowRouteWhen{Task: "p", Field: "s", Op: domain.RouteOpRegex, Value: "a+"}, nodes))
}

// The first matching entry wins even when a later entry also matches.
func TestRouteSelectFirstMatchWins(t *testing.T) {
	nodes := map[string]*domain.RunAgentFlowNode{
		"p": {Handle: "p", TerminalState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(`{"kind":"a"}`)},
	}
	route := []domain.FlowRouteEntry{
		{When: &domain.FlowRouteWhen{Task: "p", Field: "kind", Op: domain.RouteOpEq, Value: "a"}, To: "first"},
		{When: &domain.FlowRouteWhen{Task: "p", Field: "kind", Op: domain.RouteOpEq, Value: "a"}, To: "second"},
		{To: "fallback"},
	}
	assert.Equal(t, "first", selectRouteTarget(route, nodes))
}

// An uncompleted router keeps every target inactive; a completed router activates
// exactly the selected target.
func TestRouteUnresolvedRouterKeepsTargetsInactive(t *testing.T) {
	def := routeFlowDef()
	pending := map[string]*domain.RunAgentFlowNode{
		"producer": {Handle: "producer", TerminalState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(`{"kind":"a"}`)},
		"router":   {Handle: "router", TerminalState: domain.FlowNodePending},
	}
	assert.True(t, branchMismatchedTarget("branchA", def, pending))
	assert.True(t, branchMismatchedTarget("branchB", def, pending))

	resolved := map[string]*domain.RunAgentFlowNode{
		"producer": {Handle: "producer", TerminalState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(`{"kind":"a"}`)},
		"router":   {Handle: "router", TerminalState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(`{}`)},
	}
	assert.False(t, branchMismatchedTarget("branchA", def, resolved))
	assert.True(t, branchMismatchedTarget("branchB", def, resolved))
}

// A check gate and a route coexist: inactiveBranch skips the unselected target of
// each independently.
func TestRouteCoexistsWithCheckGate(t *testing.T) {
	def := &domain.FlowDefinition{Tasks: map[string]domain.FlowTask{
		"gate": {Type: domain.FlowTaskCheck, Command: "echo ok",
			Next: map[string]string{"pass": "passWork", "fail": "failWork"}},
		"router": {Type: domain.FlowTaskHero, Hero: "reader@1",
			Route: []domain.FlowRouteEntry{
				{When: &domain.FlowRouteWhen{Task: "router", Field: "kind", Op: domain.RouteOpEq, Value: "a"}, To: "branchA"},
				{To: "branchB"},
			}},
		"passWork": {Type: domain.FlowTaskHero, Hero: "reader@1"},
		"failWork": {Type: domain.FlowTaskHero, Hero: "reader@1"},
		"branchA":  {Type: domain.FlowTaskHero, Hero: "reader@1"},
		"branchB":  {Type: domain.FlowTaskHero, Hero: "reader@1"},
	}}
	nodes := map[string]*domain.RunAgentFlowNode{
		"gate":   {Handle: "gate", TerminalState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(`{"pass":true}`)},
		"router": {Handle: "router", TerminalState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(`{"kind":"a"}`)},
	}
	assert.False(t, inactiveBranch("passWork", def, nodes, map[string]bool{}))
	assert.True(t, inactiveBranch("failWork", def, nodes, map[string]bool{}))
	assert.False(t, inactiveBranch("branchA", def, nodes, map[string]bool{}))
	assert.True(t, inactiveBranch("branchB", def, nodes, map[string]bool{}))
}
