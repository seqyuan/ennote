package agentflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A ledger that cannot be written must fail the flow. The error used to be
// discarded, leaving total at 0 — which made `total > max_total_tokens` silently
// false, so a flow that could not account its spend kept dispatching as if it had
// consumed nothing. Failing is the safe direction: an auditable ledger may not
// enter a degraded mode quietly.
func TestLedgerWriteFailureFailsTheFlow(t *testing.T) {
	def := threeTaskDef()
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	fake.addTokenUsageErr = errors.New("ledger unavailable")
	children := newFakeChildren()
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)

	orch.Start(context.Background(), "flow-run-1")

	assert.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))
	run, err := fake.GetRun(context.Background(), "flow-run-1")
	require.NoError(t, err)
	assert.Contains(t, run.TerminalReason, "ledger unavailable",
		"the failure must name its cause rather than read as a generic task failure")
	assert.NotContains(t, events.types(), "flow_completed")
}

// A usage read that fails must not bill zero and carry on: the flow would
// under-report its spend and the budget check would reason about a number nobody
// verified.
func TestUsageReadFailureFailsTheFlow(t *testing.T) {
	def := threeTaskDef()
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.usageErr = errors.New("usage unreadable")
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)

	orch.Start(context.Background(), "flow-run-1")

	assert.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))
	run, err := fake.GetRun(context.Background(), "flow-run-1")
	require.NoError(t, err)
	assert.Contains(t, run.TerminalReason, "usage unreadable")
	assert.Equal(t, int64(0), run.TotalTokensUsed,
		"a failed read must not have billed a guessed amount")
}

// The cancel path is deliberately exempt: losing a token count is not as bad as
// leaving the user's stop unrecorded. A ledger failure there must still record the
// cancellation, not turn it into a failure the stop never asked for.
func TestCancelStillRecordsWhenTheLedgerFails(t *testing.T) {
	def := threeTaskDef()
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	fake.addTokenUsageErr = errors.New("ledger unavailable")
	children := newFakeChildren()
	children.blockedHandles["producer"] = true
	events := &fakeEvents{}
	orch := newOrchestrator(fake, children, events)

	orch.Start(context.Background(), "flow-run-1")
	// Same shape as TestOrchestratorCancelPropagation: let the first child dispatch
	// before the durable stop lands, so the cancel path actually runs.
	go func() {
		time.Sleep(30 * time.Millisecond)
		_ = fake.SetCancelRequested(context.Background(), "flow-run-1")
	}()

	assert.Equal(t, domain.FlowStateCancelled, waitTerminal(t, fake),
		"a ledger failure must not cost the user their stop")
}
