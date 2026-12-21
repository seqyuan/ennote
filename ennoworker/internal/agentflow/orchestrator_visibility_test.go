package agentflow

import (
	"context"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runReads and stateSnapshot read the fake directly: getRunFailFrom makes GetRun
// itself fail, so a test about an unreadable flow cannot use it to inspect the
// outcome.
func (f *fakeStore) runReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getRunCalls
}

func (f *fakeStore) stateSnapshot() domain.FlowState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.run.State
}

// A panicking orchestrator must settle its flow failed. Without the recover the
// goroutine died silently: the meta-Run stayed `running` forever, with no event,
// no log and nothing on the host saying why. The run coordinator already guards
// agent loops this way (runExecutor); the orchestration goroutine had no equivalent.
func TestOrchestratorPanicSettlesTheFlow(t *testing.T) {
	def := threeTaskDef()
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	fake.panicOnListNodes = true
	children := newFakeChildren()
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)

	orch.Start(context.Background(), "flow-run-1")

	assert.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake),
		"a panic must conclude the flow, not leave it reading running forever")
	run, err := fake.GetRun(context.Background(), "flow-run-1")
	require.NoError(t, err)
	assert.Contains(t, run.TerminalReason, "panic",
		"the durable reason must name the panic, not read as a task failure")
	assert.Contains(t, events.types(), "flow_failed")
	assert.Equal(t, domain.RunFailed, fake.anchorStatus,
		"the anchor must settle too, or the session still shows a live run")
}

// A read failure leaves the flow recoverable rather than concluding it: a
// transient failure must not end a healthy flow, and the next start's Recover
// resumes a non-terminal run. What it must not do is exit without a trace.
func TestOrchestratorUnreadableFlowStaysRecoverable(t *testing.T) {
	def := threeTaskDef()
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	fake.getRunFailFrom = 1
	children := newFakeChildren()
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)

	orch.Start(context.Background(), "flow-run-1")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && fake.runReads() == 0 {
		time.Sleep(2 * time.Millisecond)
	}
	require.Greater(t, fake.runReads(), 0, "the orchestrator must have attempted its read")

	assert.False(t, fake.stateSnapshot().Terminal(),
		"a read failure must not conclude a flow that may be perfectly healthy")
	assert.NotContains(t, events.types(), "flow_failed")
	assert.Empty(t, children.created, "nothing may be dispatched on a flow it cannot read")
}
