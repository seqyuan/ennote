package agentflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// B3 tail: a fan_out instance's provider rate-limit failure holds the whole node
// (pending + resume_at) and re-dispatches it after the delay WITHOUT spending the
// per-instance retry budget. The completed instance keeps its output and billing;
// only the failed instance runs again.
func TestFanOutInfraHoldDelaysWithoutSpendingRetry(t *testing.T) {
	def := fanOutRetryDef(2, 2)
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["scan-0"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"file":"a.go"}`)}
	children.results["scan-1"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"file":"b.go"}`)}
	children.failTimes["scan-1"] = 1
	children.failureCodes["scan-1"] = string(domain.ErrorProviderRateLimited)
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)
	_, stop := holdThenSucceedClock(fake, orch)
	defer stop()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	assert.Equal(t, 1, children.dispatched("scan-0"), "the completed instance is not re-run")
	assert.Equal(t, 2, children.dispatched("scan-1"), "held then re-dispatched once")
	node := nodesByHandle(t, fake)["scan"]
	assert.Equal(t, domain.FlowNodeCompleted, node.TerminalState)
	assert.Equal(t, 1, node.HoldCount)
	assert.Equal(t, infraHoldRateLimited, node.HoldReason)
	assert.Equal(t, 0, node.Attempts, "an infra hold never spends a retry attempt")
	assert.JSONEq(t, `[{"file":"a.go"},{"file":"b.go"}]`, string(node.OutputRef))
	assert.Contains(t, events.types(), "flow_task_held")
	run, _ := fake.GetRun(context.Background(), "flow-run-1")
	assert.Equal(t, int64(3000), run.TotalTokensUsed, "a completed instance is not billed twice")
}

// B3 tail: the node-level hold count cap bounds a fan_out instance that keeps
// hitting the same infra failure; it fails with infra_hold_exhausted. The
// completed instance is still never re-run.
func TestFanOutInfraHoldCountCapExhausts(t *testing.T) {
	fake, err := newFakeStore(fanOutDef(2))
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["scan-1"] = true
	children.failureCodes["scan-1"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.MaxInfraHoldCount = 2
	orch.MaxInfraHoldWallClock = 24 * time.Hour
	clock := &fakeClock{}
	orch.Now = clock.now
	stop := advanceUntilTerminal(fake, clock, time.Second)
	defer stop()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	node := nodesByHandle(t, fake)["scan"]
	assert.Equal(t, domain.FlowNodeFailed, node.TerminalState)
	assert.Equal(t, string(domain.ErrorInfraHoldExhausted), node.ErrorCode)
	assert.Equal(t, 2, node.HoldCount)
	assert.Equal(t, 3, children.dispatched("scan-1"), "initial dispatch + one per hold")
	assert.Equal(t, 1, children.dispatched("scan-0"), "the completed instance is never re-run")
}

// B3 tail: a product verdict (output schema) takes precedence over an infra hold
// in the same round. The completed instance's violation terminalizes the node;
// the other instance's rate-limit failure does not turn it into a hold.
func TestFanOutInfraHoldProductVerdictPrecedence(t *testing.T) {
	def := fanOutRetryDef(2, 3)
	scan := def.Tasks["scan"]
	scan.Outputs = map[string]domain.FlowPort{"file": {Type: domain.PortTypeString}}
	def.Tasks["scan"] = scan
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["scan-0"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"wrong":"a.go"}`)}
	children.failTimes["scan-1"] = 1
	children.failureCodes["scan-1"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	node := nodesByHandle(t, fake)["scan"]
	assert.Equal(t, "output_schema_violation", node.ErrorCode)
	assert.Equal(t, 0, node.HoldCount, "a product verdict is terminal, never held")
}

// B3 tail: a fan_out instance's credential failure holds the node and raises an
// actionable Attention item (auth_required), exactly as the hero path does.
func TestFanOutInfraHoldAttentionActionability(t *testing.T) {
	fake, err := newFakeStore(fanOutDef(2))
	require.NoError(t, err)
	children := newFakeChildren()
	children.failTimes["scan-1"] = 1
	children.failureCodes["scan-1"] = string(domain.ErrorProviderCredentialUnavailable)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	var gotKind string
	var gotAction bool
	var calls int
	orch.RaiseAttention = func(_ context.Context, _, _, _, _, kind, _ string, requiresAction bool) error {
		calls++
		gotKind, gotAction = kind, requiresAction
		return nil
	}
	_, stop := holdThenSucceedClock(fake, orch)
	defer stop()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	require.Equal(t, 1, calls)
	assert.Equal(t, infraHoldAuthRequired, gotKind)
	assert.True(t, gotAction)
}

// B3 tail: an optional fan_out task whose hold budget is spent is absorbed — the
// node fails with infra_hold_exhausted but the flow still completes.
func TestFanOutInfraHoldOptionalAbsorbsExhaustion(t *testing.T) {
	def := fanOutDef(2)
	scan := def.Tasks["scan"]
	scan.Optional = true
	def.Tasks["scan"] = scan
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["scan-1"] = true
	children.failureCodes["scan-1"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.MaxInfraHoldCount = 1
	orch.MaxInfraHoldWallClock = 24 * time.Hour
	clock := &fakeClock{}
	orch.Now = clock.now
	stop := advanceUntilTerminal(fake, clock, time.Second)
	defer stop()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	node := nodesByHandle(t, fake)["scan"]
	assert.Equal(t, domain.FlowNodeFailed, node.TerminalState)
	assert.Equal(t, string(domain.ErrorInfraHoldExhausted), node.ErrorCode)
}
