package store_test

// B2. Durable per-instance state of a fan_out task node. Per-instance retry keeps
// the successful instances' results and re-dispatches only the failed ones, so the
// instance map has to survive a restart against a real Session database rather
// than a fake store. The column is generic (any node row carries it), so these
// pin the CAS read/write round-trip independently of the fan_out runtime.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFlowNodeFanOutInstancesRoundTrip(t *testing.T) {
	flowRuns, runID := schedulingRunFixture(t)
	ctx := context.Background()
	producer := nodeByHandle(t, flowRuns, runID, "producer")
	assert.Empty(t, producer.FanOutInstances, "a fresh node carries no instances")

	instances := []domain.FlowFanOutInstance{
		{State: domain.FlowNodeCompleted, Attempt: 1, ChildRunID: "child-0", OutputRef: json.RawMessage(`{"summary":"ok"}`)},
		{State: domain.FlowNodeFailed, Attempt: 1, ChildRunID: "child-1"},
	}
	_, err := flowRuns.UpdateNode(ctx, runID, store.NodeUpdate{
		TaskIndex: producer.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeRunning, FanOutInstances: &instances,
	})
	require.NoError(t, err)

	read := nodeByHandle(t, flowRuns, runID, "producer")
	require.Len(t, read.FanOutInstances, 2)
	assert.Equal(t, domain.FlowNodeCompleted, read.FanOutInstances[0].State)
	assert.Equal(t, 1, read.FanOutInstances[0].Attempt)
	assert.Equal(t, "child-0", read.FanOutInstances[0].ChildRunID)
	assert.JSONEq(t, `{"summary":"ok"}`, string(read.FanOutInstances[0].OutputRef))
	assert.Equal(t, domain.FlowNodeFailed, read.FanOutInstances[1].State)
	assert.Empty(t, read.FanOutInstances[1].OutputRef)

	// A plain state write (nil FanOutInstances) leaves the instance map alone:
	// only the explicit tri-state write touches the column.
	_, err = flowRuns.UpdateNode(ctx, runID, store.NodeUpdate{
		TaskIndex: producer.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeRunning},
		SetState: domain.FlowNodeRunning, ChildRunIDs: []string{"child-0", "child-1"},
	})
	require.NoError(t, err)
	assert.Len(t, nodeByHandle(t, flowRuns, runID, "producer").FanOutInstances, 2)

	// A non-nil empty slice clears the column back to '[]'.
	empty := []domain.FlowFanOutInstance{}
	_, err = flowRuns.UpdateNode(ctx, runID, store.NodeUpdate{
		TaskIndex: producer.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeRunning},
		SetState: domain.FlowNodeRunning, FanOutInstances: &empty,
	})
	require.NoError(t, err)
	assert.Empty(t, nodeByHandle(t, flowRuns, runID, "producer").FanOutInstances)
}
