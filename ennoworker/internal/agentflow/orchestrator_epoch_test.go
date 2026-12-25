package agentflow

import (
	"context"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ownerEpoch reads the fake's current owner number without touching the read
// counter that drives the supersede knob.
func (f *fakeStore) ownerEpoch() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.epoch
}

// A resume or a recovery takes a newer token while the previous orchestrator is
// still alive. The older goroutine must notice it no longer owns the flow and
// leave — not conclude a flow the newer owner is still running. Before the epoch
// it kept writing, and a cancelled flow could be overwritten as completed.
func TestOrchestratorExitsWhenSuperseded(t *testing.T) {
	def := threeTaskDef()
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	fake.supersedeAfterEpochReads = 1
	children := newFakeChildren()
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)

	orch.Start(context.Background(), "flow-run-1")

	// Start took 1; the knob takes 2 on the second loop iteration, which is the
	// iteration that must leave.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && fake.ownerEpoch() < 2 {
		time.Sleep(2 * time.Millisecond)
	}
	require.Equal(t, int64(2), fake.ownerEpoch(), "the superseding token must have been taken")

	// Ample time for the whole three-task flow to have concluded had the
	// superseded goroutine kept running: it completes in a few poll intervals.
	time.Sleep(200 * time.Millisecond)

	run, err := fake.GetRun(context.Background(), "flow-run-1")
	require.NoError(t, err)
	assert.False(t, run.State.Terminal(),
		"a superseded orchestrator must not conclude the flow it no longer owns")
	assert.NotContains(t, events.types(), "flow_completed")
	assert.NotContains(t, events.types(), "flow_failed")
}

// Two Starts on one flow is the double-orchestrator case recovery and a resume
// produce. The newer token owns the flow; the older goroutine leaves, so the flow
// concludes exactly once instead of twice racing over the same conclusion.
func TestOrchestratorSecondStartSupersedesTheFirst(t *testing.T) {
	def := threeTaskDef()
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)

	ctx := context.Background()
	orch.Start(ctx, "flow-run-1")
	// Synchronize the supersession point: the first orchestrator must be in its
	// loop (flow_started published) before the second Start takes the token, so
	// the test exercises a mid-flight supersession instead of whatever startup
	// interleaving the scheduler happens to pick.
	started := time.Now().Add(5 * time.Second)
	for time.Now().Before(started) && !events.has("flow_started") {
		time.Sleep(time.Millisecond)
	}
	require.True(t, events.has("flow_started"), "the first orchestrator must have started the flow")
	orch.Start(ctx, "flow-run-1")
	assert.Equal(t, int64(2), fake.ownerEpoch(), "each Start takes its own token")

	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	completions := 0
	for _, kind := range events.types() {
		if kind == "flow_completed" {
			completions++
		}
	}
	assert.Equal(t, 1, completions, "the flow must conclude once, not once per orchestrator")
}

// The deterministic counterpart of the double-Start case: the epoch knob
// supersedes the owner mid-loop at a controlled read, the hook signals the
// instant it happens, and a recovery Start must conclude the flow exactly once.
// No scheduler interleaving is involved: the supersession point is the knob.
func TestOrchestratorRecoveryAfterMidLoopSupersedeConcludesOnce(t *testing.T) {
	def := threeTaskDef()
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)

	superseded := make(chan struct{}, 1)
	fake.supersedeAfterEpochReads = 2
	fake.onSupersede = func() { superseded <- struct{}{} }

	orch.Start(context.Background(), "flow-run-1")
	select {
	case <-superseded:
	case <-time.After(5 * time.Second):
		t.Fatal("the supersede knob never fired")
	}

	// The superseded owner leaves; the recovery Start owns the flow and finishes
	// the work the first owner left in flight.
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	completions := 0
	for _, kind := range events.types() {
		if kind == "flow_completed" {
			completions++
		}
	}
	assert.Equal(t, 1, completions, "recovery concludes the flow once, not once per orchestrator")
}
