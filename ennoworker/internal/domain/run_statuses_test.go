package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// everyRunStatus is the whole vocabulary. A status added to the type without a
// home here fails this test, which is the point: the queries that ask "is this
// Run still live?" read these two slices, so a status that belongs to neither
// would silently disappear from every live-work check.
var everyRunStatus = []RunStatus{
	RunQueued, RunRunning, RunWaitingForApproval, RunWaitingDelegationAdmit, RunWaitingChildren,
	RunSucceeded, RunFailed, RunCancelled, RunInterrupted,
}

func TestRunStatusListsPartitionTheVocabulary(t *testing.T) {
	seen := map[RunStatus]int{}
	for _, status := range NonTerminalRunStatuses {
		seen[status]++
	}
	for _, status := range TerminalRunStatuses {
		seen[status]++
	}
	for _, status := range everyRunStatus {
		require.Equal(t, 1, seen[status], "%s must appear in exactly one status list", status)
		assert.Equal(t, status.Terminal(), !IsNonTerminalRunStatus(status),
			"%s: Terminal() and the status lists must agree", status)
	}
	assert.Len(t, seen, len(everyRunStatus), "a status exists that neither list mentions")
}

func TestNonTerminalRunStatusesCanAllBeCancelled(t *testing.T) {
	// Cancel walks a tree and cancels every non-terminal Run it meets. If a
	// status could not transition to cancelled, the walk would abort the whole
	// transaction on a Run the product can actually be in.
	for _, status := range NonTerminalRunStatuses {
		assert.True(t, CanTransitionRun(status, RunCancelled), "%s must be cancellable", status)
	}
}
