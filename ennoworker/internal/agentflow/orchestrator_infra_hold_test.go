package agentflow

import (
	"context"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitForHold blocks until a node has taken at least one infrastructure hold. The
// cancellation test uses it to cancel while the node is still delayed.
func waitForHold(t *testing.T, fake *fakeStore, handle string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if nodesByHandle(t, fake)[handle].HoldCount >= 1 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("task %q was never held", handle)
}

// holdThenSucceedClock free-runs the clock in small steps until the flow settles.
// A small step keeps the overshoot past terminal tiny, and the caller sets a wide
// wall-clock cap so the overshoot can never exhaust the hold budget; together they
// make a hold-then-succeed test independent of scheduler timing.
func holdThenSucceedClock(fake *fakeStore, orch *Orchestrator) (*fakeClock, func()) {
	orch.MaxInfraHoldCount = 100
	orch.MaxInfraHoldWallClock = 24 * time.Hour
	clock := &fakeClock{}
	orch.Now = clock.now
	return clock, advanceUntilTerminal(fake, clock, 50*time.Millisecond)
}

// B3: a provider rate-limit failure holds the node (pending + resume_at) and
// re-dispatches it after the delay WITHOUT spending a retry attempt. The retry
// budget (declared here) is untouched; the hold budget is what bounds the delay.
func TestInfraHoldRateLimitDelaysWithoutSpendingRetry(t *testing.T) {
	def := threeTaskDef()
	producer := def.Tasks["producer"]
	producer.Retry = &domain.FlowTaskRetry{Max: 2}
	def.Tasks["producer"] = producer
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.failTimes["producer"] = 1
	children.failureCodes["producer"] = string(domain.ErrorProviderRateLimited)
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)
	_, stop := holdThenSucceedClock(fake, orch)
	defer stop()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	assert.Equal(t, 2, children.dispatched("producer"), "held then re-dispatched once")
	node := nodesByHandle(t, fake)["producer"]
	assert.Equal(t, domain.FlowNodeCompleted, node.TerminalState)
	assert.Equal(t, 1, node.HoldCount)
	assert.Equal(t, infraHoldRateLimited, node.HoldReason)
	assert.Equal(t, 0, node.Attempts, "an infra hold never spends a retry attempt")
	assert.Contains(t, events.types(), "flow_task_held")
}

// B3 baseline: a failure that is NOT a delayable infra condition still goes
// through the ordinary retry path and spends an attempt; it is never held.
func TestInfraHoldNonInfraFailureStillRetries(t *testing.T) {
	def := threeTaskDef()
	producer := def.Tasks["producer"]
	producer.Retry = &domain.FlowTaskRetry{Max: 1}
	def.Tasks["producer"] = producer
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.failTimes["producer"] = 1 // no failure code: not classifiable as infra
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	node := nodesByHandle(t, fake)["producer"]
	assert.Equal(t, 1, node.Attempts, "the ordinary retry spends an attempt")
	assert.Equal(t, 0, node.HoldCount)
	assert.Equal(t, 2, children.dispatched("producer"))
}

// B3: the hold count cap bounds the delay. A node that keeps hitting the same
// infra failure fails with infra_hold_exhausted once the cap is reached, instead
// of holding forever. The wall-clock cap is set wide so only the count bound fires.
func TestInfraHoldCountCapExhausts(t *testing.T) {
	fake, err := newFakeStore(threeTaskDef())
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["producer"] = true
	children.failureCodes["producer"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.MaxInfraHoldCount = 2
	orch.MaxInfraHoldWallClock = 24 * time.Hour
	clock := &fakeClock{}
	orch.Now = clock.now
	stop := advanceUntilTerminal(fake, clock, time.Second)
	defer stop()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	node := nodesByHandle(t, fake)["producer"]
	assert.Equal(t, domain.FlowNodeFailed, node.TerminalState)
	assert.Equal(t, string(domain.ErrorInfraHoldExhausted), node.ErrorCode)
	assert.Equal(t, 2, node.HoldCount)
	assert.Equal(t, 3, children.dispatched("producer"), "initial dispatch + one per hold")
}

// B3: the wall-clock cap bounds the delay independently of the count. Even with a
// large count cap, a node held past the wall-clock ceiling fails.
func TestInfraHoldWallClockCapExhausts(t *testing.T) {
	fake, err := newFakeStore(threeTaskDef())
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["producer"] = true
	children.failureCodes["producer"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.MaxInfraHoldCount = 100
	orch.MaxInfraHoldWallClock = 2 * time.Second
	clock := &fakeClock{}
	orch.Now = clock.now
	stop := advanceUntilTerminal(fake, clock, time.Second)
	defer stop()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	node := nodesByHandle(t, fake)["producer"]
	assert.Equal(t, string(domain.ErrorInfraHoldExhausted), node.ErrorCode)
}

// B3: an auth_required hold raises an actionable Attention item (the user must
// fix a credential); a rate_limited hold is informational.
func TestInfraHoldAttentionActionability(t *testing.T) {
	for _, tc := range []struct {
		code           string
		kind           string
		requiresAction bool
	}{
		{string(domain.ErrorProviderAuthentication), infraHoldAuthRequired, true},
		{string(domain.ErrorProviderCredentialUnavailable), infraHoldAuthRequired, true},
		{string(domain.ErrorProviderRateLimited), infraHoldRateLimited, false},
	} {
		t.Run(tc.code, func(t *testing.T) {
			fake, err := newFakeStore(threeTaskDef())
			require.NoError(t, err)
			children := newFakeChildren()
			children.failTimes["producer"] = 1
			children.failureCodes["producer"] = tc.code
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
			assert.Equal(t, tc.kind, gotKind)
			assert.Equal(t, tc.requiresAction, gotAction)
		})
	}
}

// B3: an optional task whose hold budget is spent is absorbed — the node fails
// with infra_hold_exhausted but the flow still completes.
func TestInfraHoldOptionalAbsorbsExhaustion(t *testing.T) {
	def := scheduledDef(func(task *domain.FlowTask) { task.Optional = true })
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["producer"] = true
	children.failureCodes["producer"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.MaxInfraHoldCount = 1
	orch.MaxInfraHoldWallClock = 24 * time.Hour
	clock := &fakeClock{}
	orch.Now = clock.now
	stop := advanceUntilTerminal(fake, clock, time.Second)
	defer stop()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	node := nodesByHandle(t, fake)["producer"]
	assert.Equal(t, domain.FlowNodeFailed, node.TerminalState)
	assert.Equal(t, string(domain.ErrorInfraHoldExhausted), node.ErrorCode)
}

// B3: a held node survives a restart. Recovery only reconciles running nodes, so
// a pending held node keeps its resume_at / hold_count / hold_started_at and is
// re-dispatched once the delay elapses — its hold budget is not reset.
func TestInfraHoldRecoveryPreservesHoldState(t *testing.T) {
	fake, err := newFakeStore(threeTaskDef())
	require.NoError(t, err)
	children := newFakeChildren()
	producer := nodesByHandle(t, fake)["producer"]
	resume := time.Now().Add(time.Hour)
	started := time.Now()
	count := 3
	require.NoError(t, fake.UpdateNode(context.Background(), "flow-run-1", NodeUpdate{
		TaskIndex: producer.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodePending, ChildRunID: "child-producer",
		ResumeAt: &resume, HoldReason: infraHoldRateLimited, HoldCount: &count, HoldStartedAt: &started,
	}))
	children.setStatus("child-producer", domain.RunFailed)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.MaxInfraHoldWallClock = 24 * time.Hour
	clock := &fakeClock{}
	orch.Now = clock.now
	orch.Start(context.Background(), "flow-run-1")
	// The held node is not dispatchable until its resume_at; recovery must leave
	// it pending (not reset it), so the flow waits rather than re-running early.
	time.Sleep(20 * time.Millisecond)
	assert.Equal(t, domain.FlowNodePending, nodesByHandle(t, fake)["producer"].TerminalState)
	assert.Equal(t, 0, children.dispatched("producer"))
	clock.advance(2 * time.Hour) // past the seeded resume_at
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	node := nodesByHandle(t, fake)["producer"]
	assert.Equal(t, domain.FlowNodeCompleted, node.TerminalState)
	assert.Equal(t, 3, node.HoldCount, "recovery preserves the spent hold budget")
	assert.Equal(t, 1, children.dispatched("producer"), "only the post-resume re-dispatch")
}

// B3: cancelling a flow whose next task is held cancels the held node rather than
// waiting out its delay or failing the flow as unrunnable.
func TestInfraHoldCancelledFlowCancelsHeldNode(t *testing.T) {
	fake, err := newFakeStore(threeTaskDef())
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["producer"] = true
	children.failureCodes["producer"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.MaxInfraHoldCount = 100
	orch.Start(context.Background(), "flow-run-1")
	waitForHold(t, fake, "producer")
	require.NoError(t, fake.SetCancelRequested(context.Background(), "flow-run-1"))
	require.Equal(t, domain.FlowStateCancelled, waitTerminal(t, fake))
	assert.Equal(t, domain.FlowNodeCancelled, nodesByHandle(t, fake)["producer"].TerminalState)
}

// A hold budget that runs out decides to fail the node, but the write can still
// lose its CAS to a fold that settled the node first (that fold writes the hold
// that resets it to pending). The flow must then follow that fold: failing it on
// a write this path does not own leaves the flow terminal while the node is
// pending — the shape a coverage-instrumented CI runner produced.
func TestInfraHoldExhaustLostCASDoesNotFailTheFlow(t *testing.T) {
	fake, err := newFakeStore(threeTaskDef())
	require.NoError(t, err)
	// The node sits PENDING (a hold landed) while this path expects RUNNING, so
	// its failed write loses the CAS exactly as a concurrent fold would make it.
	for i := range fake.nodes {
		if fake.nodes[i].Handle == "producer" {
			fake.nodes[i].TerminalState = domain.FlowNodePending
			fake.nodes[i].HoldCount = 2
		}
	}
	orch := newOrchestrator(fake, newFakeChildren(), &fakeEvents{})
	orch.MaxInfraHoldCount = 2

	node := nodesByHandle(t, fake)["producer"]
	orch.exhaustInfraHold(context.Background(), "flow-run-1", node, 0, nil)

	run, err := fake.GetRun(context.Background(), "flow-run-1")
	require.NoError(t, err)
	assert.False(t, run.State.Terminal(), "a lost node write must not end the flow")
	after := nodesByHandle(t, fake)["producer"]
	assert.Equal(t, domain.FlowNodePending, after.TerminalState, "the other fold's hold stands")
}
