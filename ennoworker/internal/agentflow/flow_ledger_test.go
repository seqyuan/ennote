package agentflow

import (
	"context"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A flow that fails still spent what it spent. fail() used to write 0 to the
// ledger, so every non-acceptance failure — an unresolvable goal, a dispatch
// error, a crashed recovery — reported zero usage for a flow that billed. That
// is the one number an auditable runtime must never get wrong.
func TestFailKeepsTokenLedger(t *testing.T) {
	fake, err := newFakeStore(makerCheckerDef(2))
	require.NoError(t, err)
	fake.mu.Lock()
	fake.run.TotalTokensUsed = 4321
	fake.mu.Unlock()
	orch := newOrchestrator(fake, newFakeChildren(), &fakeEvents{})

	orch.fail(context.Background(), "flow-run-1", "dispatch exploded")

	run, err := fake.GetRun(context.Background(), "flow-run-1")
	require.NoError(t, err)
	assert.Equal(t, domain.FlowStateFailed, run.State)
	assert.Equal(t, int64(4321), run.TotalTokensUsed, "a failed flow keeps the tokens already spent")
}
