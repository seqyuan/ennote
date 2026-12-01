package agentflow

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resolveLog records ResolveAttention calls. The seam fires from the orchestrator
// goroutine's exit reconciliation (after the flow state is already terminal), so
// the test reads it only after waitTerminal returns; the mutex bridges those two
// goroutines without racing.
type resolveLog struct {
	mu      sync.Mutex
	entries []string
}

func (l *resolveLog) seam() func(context.Context, string, string) error {
	return func(_ context.Context, runID, taskHandle string) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.entries = append(l.entries, runID+":"+taskHandle)
		return nil
	}
}

func (l *resolveLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.entries...)
}

// waitResolve blocks until at least n resolutions have landed. Exit reconciliation
// runs just after the flow state turns terminal, so waitTerminal alone does not
// guarantee the seam has fired yet.
func waitResolve(t *testing.T, l *resolveLog, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return len(l.snapshot()) >= n },
		2*time.Second, time.Millisecond, "expected %d attention resolution(s)", n)
}

// B3 tail: a held node that completes resolves its Attention item exactly once.
func TestInfraHoldResolvesAttentionOnCompletion(t *testing.T) {
	fake, err := newFakeStore(threeTaskDef())
	require.NoError(t, err)
	children := newFakeChildren()
	children.failTimes["producer"] = 1
	children.failureCodes["producer"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	log := &resolveLog{}
	orch.ResolveAttention = log.seam()
	_, stop := holdThenSucceedClock(fake, orch)
	defer stop()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	waitResolve(t, log, 1)
	assert.Equal(t, []string{"flow-run-1:producer"}, log.snapshot())
}

// B3 tail: a held node whose hold budget is spent (failed) still resolves its item.
func TestInfraHoldResolvesAttentionOnExhaustion(t *testing.T) {
	fake, err := newFakeStore(threeTaskDef())
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["producer"] = true
	children.failureCodes["producer"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.MaxInfraHoldCount = 1
	orch.MaxInfraHoldWallClock = 24 * time.Hour
	log := &resolveLog{}
	orch.ResolveAttention = log.seam()
	clock := &fakeClock{}
	orch.Now = clock.now
	stop := advanceUntilTerminal(fake, clock, time.Second)
	defer stop()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))
	waitResolve(t, log, 1)
	assert.Len(t, log.snapshot(), 1)
}

// B3 tail: cancelling a flow resolves the held node's item (the delay is over).
func TestInfraHoldResolvesAttentionOnCancel(t *testing.T) {
	fake, err := newFakeStore(threeTaskDef())
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["producer"] = true
	children.failureCodes["producer"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.MaxInfraHoldCount = 100
	log := &resolveLog{}
	orch.ResolveAttention = log.seam()
	orch.Start(context.Background(), "flow-run-1")
	waitForHold(t, fake, "producer")
	require.NoError(t, fake.SetCancelRequested(context.Background(), "flow-run-1"))
	require.Equal(t, domain.FlowStateCancelled, waitTerminal(t, fake))
	waitResolve(t, log, 1)
	assert.Equal(t, []string{"flow-run-1:producer"}, log.snapshot())
}

// B3 tail: an optional held node that settles early resolves once, not on every
// poll tick while the rest of the flow drains (dedup).
func TestInfraHoldResolveDedupOptional(t *testing.T) {
	def := scheduledDef(func(task *domain.FlowTask) { task.Optional = true })
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["producer"] = true
	children.failureCodes["producer"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.MaxInfraHoldCount = 1
	orch.MaxInfraHoldWallClock = 24 * time.Hour
	log := &resolveLog{}
	orch.ResolveAttention = log.seam()
	clock := &fakeClock{}
	orch.Now = clock.now
	stop := advanceUntilTerminal(fake, clock, time.Second)
	defer stop()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	waitResolve(t, log, 1)
	assert.Len(t, log.snapshot(), 1, "resolution is deduplicated across poll ticks")
}

// B3 tail: a nil ResolveAttention seam disables resolution only; the hold and
// re-dispatch still work.
func TestInfraHoldResolveNilSeam(t *testing.T) {
	fake, err := newFakeStore(threeTaskDef())
	require.NoError(t, err)
	children := newFakeChildren()
	children.failTimes["producer"] = 1
	children.failureCodes["producer"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	_, stop := holdThenSucceedClock(fake, orch)
	defer stop()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
}
