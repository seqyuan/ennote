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
