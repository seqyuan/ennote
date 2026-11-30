package agentflow

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A fan_out dispatch loop that aborts mid-way must stop the instances it already
// created. The reachable trigger is a re-dispatch of the same parent Run (a
// resume) exhausting the Hero's cumulative invocation quota: the first instance
// of the new round fits, the second is refused, and the first would otherwise
// outlive its node as a live child nobody settles.
//
// The stop must go through stopOnly. An ordinary cancel target CASes the node to
// cancelled and clears its error code, while failTask's CAS expects running - so
// the two writes fight and the creation-failure code is lost.
func TestFanOutCreateFailureStopsRecordedInstances(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode string
	}{
		{
			name:     "admission refusal",
			err:      fmt.Errorf("%w: %w: Hero invocation limit exceeded (4 of 3 used)", ErrChildAdmissionRejected, errors.New("delegation is not authorized")),
			wantCode: "fan_out_admission_rejected",
		},
		{
			name:     "other creation failure",
			err:      errors.New("database is locked"),
			wantCode: "fan_out_child_create_failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, err := newFakeStore(fanOutDef(2))
			require.NoError(t, err)
			children := newFakeChildren()
			// The first instance stays alive until something stops it, so "the stop
			// was delivered" is observable rather than assumed.
			children.blockedHandles["scan-0"] = true
			children.createErr["scan-1"] = tc.err
			orch := newOrchestrator(fake, children, &fakeEvents{})
			orch.Start(context.Background(), "flow-run-1")
			assert.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

			nodes, err := fake.ListNodes(context.Background(), "flow-run-1")
			require.NoError(t, err)
			var scan *domain.RunAgentFlowNode
			for _, n := range nodes {
				if n.Handle == "scan" {
					scan = n
				}
			}
			require.NotNil(t, scan)
			assert.Equal(t, domain.FlowNodeFailed, scan.TerminalState, "the node records the failure, not a cancellation")
			assert.Equal(t, tc.wantCode, scan.ErrorCode)
			assert.Zero(t, fake.cancelWrites[scan.TaskIndex], "stopOnly must not write the node cancelled")

			require.Len(t, scan.ChildRunIDs, 1, "the instance created before the refusal stays recorded")
			status, err := children.ChildRunStatus(context.Background(), scan.ChildRunIDs[0])
			require.NoError(t, err)
			assert.Equal(t, domain.RunCancelled, status, "the recorded instance was stopped, not leaked")
		})
	}
}

// Losing the record of a later instance must stop the earlier ones too: they are
// durable on the node, and the node is about to fail.
func TestFanOutRecordFailureStopsEarlierInstances(t *testing.T) {
	fake, err := newFakeStore(fanOutDef(2))
	require.NoError(t, err)
	for _, node := range fake.nodes {
		if node.Handle == "scan" {
			fake.recordFailAt[node.TaskIndex] = 2
		}
	}
	children := newFakeChildren()
	children.blockedHandles["scan-0"] = true
	children.blockedHandles["scan-1"] = true
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	nodes, err := fake.ListNodes(context.Background(), "flow-run-1")
	require.NoError(t, err)
	var scan *domain.RunAgentFlowNode
	for _, n := range nodes {
		if n.Handle == "scan" {
			scan = n
		}
	}
	require.NotNil(t, scan)
	assert.Equal(t, domain.FlowNodeFailed, scan.TerminalState)
	assert.Equal(t, "fan_out_child_record_failed", scan.ErrorCode)
	assert.Zero(t, fake.cancelWrites[scan.TaskIndex])

	// Both children exist; the second one's record was refused, so the node only
	// knows the first. Neither may be left running.
	ids := children.childIDsOf("scan-0")
	require.Len(t, ids, 1)
	for _, handle := range []string{"scan-0", "scan-1"} {
		for _, id := range children.childIDsOf(handle) {
			status, err := children.ChildRunStatus(context.Background(), id)
			require.NoError(t, err)
			assert.Equal(t, domain.RunCancelled, status, "%s was stopped", handle)
		}
	}
}

// A refusal on the FIRST instance has nothing to stop: the node still fails with
// the named code, and no cancel write is invented for an empty instance set.
func TestFanOutFirstInstanceRefusalFailsNode(t *testing.T) {
	fake, err := newFakeStore(fanOutDef(2))
	require.NoError(t, err)
	children := newFakeChildren()
	children.createErr["scan-0"] = fmt.Errorf("%w: %w: quota exhausted",
		ErrChildAdmissionRejected, errors.New("delegation is not authorized"))
	orch := newOrchestrator(fake, children, &fakeEvents{})
	orch.Start(context.Background(), "flow-run-1")
	assert.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	nodes, err := fake.ListNodes(context.Background(), "flow-run-1")
	require.NoError(t, err)
	for _, n := range nodes {
		if n.Handle != "scan" {
			continue
		}
		assert.Equal(t, domain.FlowNodeFailed, n.TerminalState)
		assert.Equal(t, "fan_out_admission_rejected", n.ErrorCode)
		assert.Empty(t, n.ChildRunIDs)
		assert.Zero(t, fake.cancelWrites[n.TaskIndex])
	}
	assert.Empty(t, children.childIDsOf("scan-0"), "no instance of the fan_out task was materialized")
}
