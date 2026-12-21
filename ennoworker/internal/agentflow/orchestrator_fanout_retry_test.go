package agentflow

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fanOutRetryDef is fanOutDef with a per-instance retry budget on the scan task.
func fanOutRetryDef(min, retryMax int) *domain.FlowDefinition {
	def := fanOutDef(min)
	scan := def.Tasks["scan"]
	scan.Retry = &domain.FlowTaskRetry{Max: retryMax}
	def.Tasks["scan"] = scan
	return def
}

// B2: one failing instance is re-dispatched on its own; the successful instance
// is never re-run, its payload is unchanged, and its usage is not counted twice.
func TestFanOutInstanceRetryRerunsOnlyFailedInstance(t *testing.T) {
	def := fanOutRetryDef(2, 2)
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["scan-0"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"file":"a.go"}`)}
	children.results["scan-1"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"file":"b.go"}`)}
	// scan-1 fails its first dispatch and succeeds its second.
	children.failTimes["scan-1"] = 1
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	assert.Equal(t, 1, children.dispatched("scan-0"), "the successful instance is not re-run")
	assert.Equal(t, 2, children.dispatched("scan-1"), "only the failed instance is retried")
	scanNode := nodesByHandle(t, fake)["scan"]
	assert.Equal(t, domain.FlowNodeCompleted, scanNode.TerminalState)
	assert.JSONEq(t, `[{"file":"a.go"},{"file":"b.go"}]`, string(scanNode.OutputRef),
		"the aggregate keeps the successful instance's payload in order")
	// producer (1000) + scan-0 (1000, billed once) + scan-1 (1000, billed on its
	// successful retry): the failed first dispatch of scan-1 is not billed.
	run, _ := fake.GetRun(context.Background(), "flow-run-1")
	assert.Equal(t, int64(3000), run.TotalTokensUsed, "a completed instance is not billed twice")
}

// B2: the per-instance budget bounds dispatches. retry.max=1 means at most two
// dispatches per instance; an instance that fails both fails the task.
func TestFanOutInstanceRetryBudgetExhaustedFails(t *testing.T) {
	def := fanOutRetryDef(2, 1)
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.failTimes["scan-1"] = 2 // fails dispatch 1 and 2; budget is 1+1=2
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))
	assert.Equal(t, 2, children.dispatched("scan-1"), "1 + retry.max dispatches, no more")
	assert.Equal(t, 1, children.dispatched("scan-0"))
	assert.Equal(t, domain.FlowNodeFailed, nodesByHandle(t, fake)["scan"].TerminalState)
}

// B2 baseline: a fan_out without retry still fails on the first instance failure
// (one dispatch per instance), exactly as before per-instance retry existed.
func TestFanOutWithoutRetryFailsOnFirstFailure(t *testing.T) {
	def := fanOutDef(2)
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["scan-1"] = true
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))
	assert.Equal(t, 1, children.dispatched("scan-1"), "no retry budget means one dispatch")
	assert.Equal(t, 1, children.dispatched("scan-0"))
}

// B2: a verdict about the product (output schema) is terminal and never retried,
// even when the task declares a retry budget. Re-running it would hide the problem.
func TestFanOutInstanceViolationIsNotRetried(t *testing.T) {
	def := fanOutRetryDef(2, 3)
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
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))
	assert.Equal(t, 1, children.dispatched("scan-1"), "a schema verdict is not retried")
	scanNode := nodesByHandle(t, fake)["scan"]
	assert.Equal(t, "output_schema_violation", scanNode.ErrorCode)
	assert.JSONEq(t, `{"wrong":"b.go"}`, string(scanNode.OutputRef))
}

// B2 recovery: a crashed fan_out node re-dispatches only its non-completed
// instances. A completed instance keeps its folded output and is never re-run.
func TestFanOutRecoveryPreservesCompletedInstance(t *testing.T) {
	def := fanOutRetryDef(2, 2)
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.results["scan-1"] = &domain.SubmitResult{Status: domain.SubmitCompleted,
		Payload: json.RawMessage(`{"file":"b.go"}`)}
	// producer completed before the crash; scan crashed mid-flight with instance 0
	// completed (output folded) and instance 1 still running.
	producer := nodesByHandle(t, fake)["producer"]
	require.NoError(t, fake.UpdateNode(context.Background(), "flow-run-1", NodeUpdate{
		TaskIndex: producer.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(`{"changedFiles":["p.go"]}`),
	}))
	scan := nodesByHandle(t, fake)["scan"]
	instances := []domain.FlowFanOutInstance{
		{State: domain.FlowNodeCompleted, Attempt: 1, ChildRunID: "child-scan-0", OutputRef: json.RawMessage(`{"file":"a.go"}`)},
		{State: domain.FlowNodeRunning, Attempt: 1, ChildRunID: "child-scan-1-crashed"},
	}
	require.NoError(t, fake.UpdateNode(context.Background(), "flow-run-1", NodeUpdate{
		TaskIndex: scan.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeRunning, ChildRunIDs: []string{"child-scan-0", "child-scan-1-crashed"},
		FanOutInstances: &instances,
	}))
	children.status["child-scan-0"] = domain.RunSucceeded
	children.status["child-scan-1-crashed"] = domain.RunRunning
	fake.mu.Lock()
	fake.run.State = domain.FlowStateRunning
	fake.mu.Unlock()

	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Recover(context.Background(), []string{"flow-run-1"})
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	assert.Equal(t, 0, children.dispatched("scan-0"), "the completed instance is not re-dispatched")
	assert.Equal(t, 1, children.dispatched("scan-1"), "only the crashed instance runs again")
	scanNode := nodesByHandle(t, fake)["scan"]
	assert.JSONEq(t, `[{"file":"a.go"},{"file":"b.go"}]`, string(scanNode.OutputRef),
		"the completed instance's persisted output is kept in the aggregate")
}

// B2 recovery: a fan_out node whose instances all completed before the crash folds
// its aggregate directly from the persisted outputs, without re-dispatching anyone.
func TestFanOutRecoveryFoldsAllCompletedInstances(t *testing.T) {
	def := fanOutRetryDef(2, 2)
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	producer := nodesByHandle(t, fake)["producer"]
	require.NoError(t, fake.UpdateNode(context.Background(), "flow-run-1", NodeUpdate{
		TaskIndex: producer.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(`{"changedFiles":["p.go"]}`),
	}))
	scan := nodesByHandle(t, fake)["scan"]
	instances := []domain.FlowFanOutInstance{
		{State: domain.FlowNodeCompleted, Attempt: 1, ChildRunID: "child-scan-0", OutputRef: json.RawMessage(`{"file":"a.go"}`)},
		{State: domain.FlowNodeCompleted, Attempt: 1, ChildRunID: "child-scan-1", OutputRef: json.RawMessage(`{"file":"b.go"}`)},
	}
	require.NoError(t, fake.UpdateNode(context.Background(), "flow-run-1", NodeUpdate{
		TaskIndex: scan.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeRunning, ChildRunIDs: []string{"child-scan-0", "child-scan-1"},
		FanOutInstances: &instances,
	}))
	children.status["child-scan-0"] = domain.RunSucceeded
	children.status["child-scan-1"] = domain.RunSucceeded
	fake.mu.Lock()
	fake.run.State = domain.FlowStateRunning
	fake.mu.Unlock()

	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Recover(context.Background(), []string{"flow-run-1"})
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	assert.Equal(t, 0, children.dispatched("scan-0"))
	assert.Equal(t, 0, children.dispatched("scan-1"))
	assert.JSONEq(t, `[{"file":"a.go"},{"file":"b.go"}]`, string(nodesByHandle(t, fake)["scan"].OutputRef))
}

// A crash must not re-grant the automatic retry budget. Recovery still dispatches
// the unfinished instance once — recovery is not a retry, and the hero dispatch
// gate never consults Attempts either — but the retries after it are bounded by
// what was already spent. Resetting Attempt to zero gave a crash loop a fresh
// 1+retryMax dispatches every time.
func TestFanOutRecoveryDoesNotRegrantAnExhaustedRetryBudget(t *testing.T) {
	def := fanOutRetryDef(2, 1)
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["scan-1"] = true
	producer := nodesByHandle(t, fake)["producer"]
	require.NoError(t, fake.UpdateNode(context.Background(), "flow-run-1", NodeUpdate{
		TaskIndex: producer.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeCompleted, OutputRef: json.RawMessage(`{"changedFiles":["p.go"]}`),
	}))
	scan := nodesByHandle(t, fake)["scan"]
	// retryMax 1 admits Attempt 0 and 1. Attempt 2 means both dispatches already ran,
	// so this instance has no automatic retry budget left when the crash hits.
	instances := []domain.FlowFanOutInstance{
		{State: domain.FlowNodeCompleted, Attempt: 1, ChildRunID: "child-scan-0", OutputRef: json.RawMessage(`{"file":"a.go"}`)},
		{State: domain.FlowNodeRunning, Attempt: 2, ChildRunID: "child-scan-1-crashed"},
	}
	require.NoError(t, fake.UpdateNode(context.Background(), "flow-run-1", NodeUpdate{
		TaskIndex: scan.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeRunning, ChildRunIDs: []string{"child-scan-0", "child-scan-1-crashed"},
		FanOutInstances: &instances,
	}))
	children.status["child-scan-0"] = domain.RunSucceeded
	children.status["child-scan-1-crashed"] = domain.RunRunning
	fake.mu.Lock()
	fake.run.State = domain.FlowStateRunning
	fake.mu.Unlock()

	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Recover(context.Background(), []string{"flow-run-1"})

	assert.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))
	// Exactly one: the recovery dispatch. A re-granted budget would have run it
	// 1+retryMax = 2 times.
	assert.Equal(t, 1, children.dispatched("scan-1"),
		"a crash must not re-grant the automatic retry budget the instance already spent")
	assert.Equal(t, 0, children.dispatched("scan-0"), "the completed instance is never re-run")
}

// An infra hold is a delay, not a product failure, so it DOES re-grant the
// per-instance budget — explicitly, at the hold, rather than by the resume path
// treating every restart as a fresh grant.
func TestFanOutInfraHoldRegrantsBudgetButCrashDoesNot(t *testing.T) {
	def := fanOutRetryDef(1, 0)
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	// retryMax 0: one dispatch only. An infra failure must still get another go
	// after the hold, because a rate limit is not the product failing. Fan-out
	// children are keyed per instance, so the handle is scan-0.
	children.failureCodes["scan-0"] = string(domain.ErrorProviderRateLimited)
	children.failHandles["scan-0"] = true
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)
	orch.PollInterval = time.Millisecond

	orch.Start(context.Background(), "flow-run-1")

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !slices.Contains(events.types(), "flow_task_held") {
		time.Sleep(2 * time.Millisecond)
	}
	require.Contains(t, events.types(), "flow_task_held", "an infra failure must hold, not spend retry")
	scan := nodesByHandle(t, fake)["scan"]
	require.Len(t, scan.FanOutInstances, 1)
	assert.Equal(t, 0, scan.FanOutInstances[0].Attempt,
		"the hold re-grants the budget explicitly, so the delay does not spend retry")
}
