package agentflow

import (
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The convergence is a pure refactor of the branch substrate: it touches no domain
// field or normalize rule, so a next-bearing graph and a route-bearing graph must
// digest exactly as before. Baselines captured before the unification.
func TestConfigDigestUnchangedByBranchUnification(t *testing.T) {
	branch, err := ConfigDigest(branchFlowDef())
	require.NoError(t, err)
	assert.Equal(t, "23cd5c7a9cca0bac1453722187d2420f90e02473dc9bab6d06ec35fce7dc1faf", branch,
		"next{pass,fail} keeps its normalized form; the substrate refactor must not move its digest")

	route, err := ConfigDigest(routeFlowDef())
	require.NoError(t, err)
	assert.Equal(t, "d6269de6325f323085c5d518e5d14e3669fb2bae812d9d55360d66a9f5745b96", route,
		"route keeps its normalized form and entry order")
}

// branchProjection is the single target source for both the publish claims and the
// runtime inactivity join. It dispatches on type: a check projects pass/fail, a hero
// projects its route entries, and the inert cross-combinations (next on a hero,
// route on a check) project nothing.
func TestBranchProjection(t *testing.T) {
	check := domain.FlowTask{Type: domain.FlowTaskCheck, Command: "echo ok",
		Next: map[string]string{"pass": "passWork", "fail": "failWork"}}
	assert.Equal(t, []branchTarget{{"passWork", "pass"}, {"failWork", "fail"}}, branchProjection(check))

	router := domain.FlowTask{Type: domain.FlowTaskHero, Hero: "reader@1",
		Route: []domain.FlowRouteEntry{
			{When: &domain.FlowRouteWhen{Task: "router", Field: "kind", Op: domain.RouteOpEq, Value: "a"}, To: "branchA"},
			{To: "branchB"},
		}}
	assert.Equal(t, []branchTarget{{"branchA", "route:branchA"}, {"branchB", "route:branchB"}}, branchProjection(router))

	heroWithNext := domain.FlowTask{Type: domain.FlowTaskHero, Next: map[string]string{"pass": "x"}}
	assert.Empty(t, branchProjection(heroWithNext), "next on a hero is inert")
	checkWithRoute := domain.FlowTask{Type: domain.FlowTaskCheck, Route: []domain.FlowRouteEntry{{To: "x"}}}
	assert.Empty(t, branchProjection(checkWithRoute), "route on a check is inert (publish refuses it)")

	assert.Empty(t, branchProjection(domain.FlowTask{Type: domain.FlowTaskHero, Terminal: &domain.FlowTerminal{Status: "success"}}))
	assert.Empty(t, branchProjection(domain.FlowTask{Type: domain.FlowTaskHero, Hero: "reader@1"}))
}

// selectBranchTarget reads a check's verdict from its own checkpoint — the check
// side of the one selector the inactivity join dispatches to.
func TestSelectBranchTargetCheckVerdict(t *testing.T) {
	task := domain.FlowTask{Type: domain.FlowTaskCheck, Next: map[string]string{"pass": "passWork", "fail": "failWork"}}
	pass := &domain.RunAgentFlowNode{OutputRef: json.RawMessage(`{"pass":true}`)}
	fail := &domain.RunAgentFlowNode{OutputRef: json.RawMessage(`{"pass":false}`)}
	assert.Equal(t, "passWork", selectBranchTarget(task, pass, nil))
	assert.Equal(t, "failWork", selectBranchTarget(task, fail, nil))
}

// The check side of the unified inactivity join: an unresolved gate keeps both
// targets inactive; a resolved verdict activates exactly its selected target; a
// failed gate selects no branch.
func TestBranchMismatchedTargetCheckGate(t *testing.T) {
	def := branchFlowDef()
	pending := map[string]*domain.RunAgentFlowNode{"gate": {Handle: "gate", TerminalState: domain.FlowNodePending}}
	assert.True(t, branchMismatchedTarget("passWork", def, pending))
	assert.True(t, branchMismatchedTarget("failWork", def, pending))

	pass := map[string]*domain.RunAgentFlowNode{
		"gate": {Handle: "gate", TerminalState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(`{"pass":true}`)}}
	assert.False(t, branchMismatchedTarget("passWork", def, pass))
	assert.True(t, branchMismatchedTarget("failWork", def, pass))

	fail := map[string]*domain.RunAgentFlowNode{
		"gate": {Handle: "gate", TerminalState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(`{"pass":false}`)}}
	assert.True(t, branchMismatchedTarget("passWork", def, fail))
	assert.False(t, branchMismatchedTarget("failWork", def, fail))

	failed := map[string]*domain.RunAgentFlowNode{
		"gate": {Handle: "gate", TerminalState: domain.FlowNodeFailed}}
	assert.True(t, branchMismatchedTarget("passWork", def, failed), "a failed gate selects no branch")
	assert.True(t, branchMismatchedTarget("failWork", def, failed))
}
