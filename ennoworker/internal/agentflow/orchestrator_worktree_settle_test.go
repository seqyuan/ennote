package agentflow

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// settleCall is one recorded SettleWorktree invocation.
type settleCall struct {
	sessionID string
	worktree  domain.FlowWorktree
	merge     bool
}

// settleRecorder wires a recording SettleWorktree seam; mergeErr, when set, is
// returned for merge calls (a merge conflict), while discards always succeed.
func settleRecorder(orch *Orchestrator, mergeErr error) *[]settleCall {
	var mu sync.Mutex
	calls := &[]settleCall{}
	orch.SettleWorktree = func(ctx context.Context, sessionID string, worktree *domain.FlowWorktree, merge bool) error {
		mu.Lock()
		*calls = append(*calls, settleCall{sessionID: sessionID, worktree: *worktree, merge: merge})
		mu.Unlock()
		if merge && mergeErr != nil {
			return mergeErr
		}
		return nil
	}
	return calls
}

func settledCalls(t *testing.T, calls *[]settleCall) []settleCall {
	t.Helper()
	return append([]settleCall(nil), *calls...)
}

// requireCompleted waits for the terminal state and names the terminal reason
// when it is not completion, so a fixture mistake is readable in the failure.
func requireCompleted(t *testing.T, fake *fakeStore) {
	t.Helper()
	state := waitTerminal(t, fake)
	run, _ := fake.GetRun(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, state, "terminal reason: %s", run.TerminalReason)
}

func testWorktree() *domain.FlowWorktree {
	return &domain.FlowWorktree{Root: "/home/u/.ennote/runtime/worktrees/flow-run-1/producer",
		Branch: "ennote/flow-run-1/producer/task", BaseCommit: "abc123"}
}

// provisionerReturning wires a provisioner that always hands back want.
func provisionerReturning(orch *Orchestrator, want *domain.FlowWorktree) *int {
	calls := new(int)
	orch.ProvisionWorktree = func(ctx context.Context, sessionID, flowRunID string, node *domain.RunAgentFlowNode) (*domain.FlowWorktree, error) {
		*calls++
		return want, nil
	}
	return calls
}

// The completed checkpoint merges the writer's branch into canonical BEFORE it
// claims completion, and clears the worktree fact in the same CAS.
func TestSettleMergesWorktreeOnCompletion(t *testing.T) {
	_, fake := isolationDef(t)
	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	want := testWorktree()
	provisionerReturning(orch, want)
	calls := settleRecorder(orch, nil)
	// The run-exit reconcile fires AFTER the terminal state, so the test must
	// receive the call rather than read a slice the run goroutine may still write.
	reconciled := make(chan []string, 1)
	orch.ReconcileWorktrees = func(ctx context.Context, sessionID, flowRunID string, keep []string) error {
		assert.Equal(t, "session-1", sessionID)
		assert.Equal(t, "flow-run-1", flowRunID)
		reconciled <- keep
		return nil
	}

	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))

	recorded := settledCalls(t, calls)
	require.Len(t, recorded, 1, "exactly the writer settles a worktree")
	assert.Equal(t, settleCall{sessionID: "session-1", worktree: *want, merge: true}, recorded[0])
	assert.Nil(t, nodeByHandle(t, fake, "producer").Worktree, "the completed CAS clears the fact")
	select {
	case keep := <-reconciled:
		assert.Empty(t, keep, "a settled run claims no worktree")
	case <-time.After(2 * time.Second):
		t.Fatal("the run exit did not reconcile worktrees")
	}
}

// A merge conflict fails the task (non-retryable) and the flow, and KEEPS the
// worktree and branch: they are the evidence a human or a later fixer needs.
func TestMergeFailureFailsFlowAndKeepsWorktree(t *testing.T) {
	_, fake := isolationDef(t)
	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	want := testWorktree()
	provisionerReturning(orch, want)
	calls := settleRecorder(orch, errors.New("CONFLICT (content): Merge conflict in src/a.go"))
	reconciled := make(chan []string, 1)
	orch.ReconcileWorktrees = func(ctx context.Context, sessionID, flowRunID string, keep []string) error {
		reconciled <- keep
		return nil
	}

	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	node := nodeByHandle(t, fake, "producer")
	assert.Equal(t, domain.FlowNodeFailed, node.TerminalState)
	assert.Equal(t, "worktree_merge_failed", node.ErrorCode)
	assert.Equal(t, want, node.Worktree, "the conflict evidence must survive the failure")
	recorded := settledCalls(t, calls)
	require.Len(t, recorded, 1)
	assert.True(t, recorded[0].merge, "a merge failure must not be followed by a discard")
	select {
	case keep := <-reconciled:
		assert.Equal(t, []string{want.Branch}, keep, "reconciliation must not prune the evidence")
	case <-time.After(2 * time.Second):
		t.Fatal("the run exit did not reconcile worktrees")
	}
	run, _ := fake.GetRun(context.Background(), "flow-run-1")
	assert.Contains(t, run.TerminalReason, "worktree_merge_failed")
}

// `optional` absorbs a merge failure exactly like any other non-retryable
// failure: the node records it, the flow completes, the worktree stays.
func TestMergeFailureOptionalIsAbsorbed(t *testing.T) {
	_, fake := isolationDefWith(t, func(def *domain.FlowDefinition) {
		producer := def.Tasks["producer"]
		producer.Optional = true
		def.Tasks["producer"] = producer
		// The reviewer must not reference the failed optional task's output: that
		// reference is refused at goal resolution, which is a different failure.
		reviewer := def.Tasks["reviewer"]
		reviewer.Goal = "Review the workspace"
		def.Tasks["reviewer"] = reviewer
	})
	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	want := testWorktree()
	provisionerReturning(orch, want)
	settleRecorder(orch, errors.New("merge conflict"))

	orch.Start(context.Background(), "flow-run-1")
	requireCompleted(t, fake)
	node := nodeByHandle(t, fake, "producer")
	assert.Equal(t, domain.FlowNodeFailed, node.TerminalState)
	assert.Equal(t, "worktree_merge_failed", node.ErrorCode)
	assert.Equal(t, want, node.Worktree)
}

// A failed child discards its worktree WITHOUT merging: the attempt's work is
// not landed, and the terminal CAS clears the fact.
func TestFailedChildDiscardsWorktreeWithoutMerge(t *testing.T) {
	_, fake := isolationDef(t)
	children := newFakeChildren()
	children.failHandles["producer"] = true
	orch := newOrchestrator(fake, children, &fakeEvents{})
	want := testWorktree()
	provisionerReturning(orch, want)
	calls := settleRecorder(orch, nil)

	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	recorded := settledCalls(t, calls)
	require.Len(t, recorded, 1)
	assert.Equal(t, settleCall{sessionID: "session-1", worktree: *want, merge: false}, recorded[0])
	node := nodeByHandle(t, fake, "producer")
	assert.Equal(t, domain.FlowNodeFailed, node.TerminalState)
	assert.Nil(t, node.Worktree)
}

// A retry keeps the worktree for the provisioner to reuse: no discard, no
// merge until the attempt that succeeds settles.
func TestRetryKeepsWorktreeForReuse(t *testing.T) {
	_, fake := isolationDefWith(t, func(def *domain.FlowDefinition) {
		producer := def.Tasks["producer"]
		producer.Retry = &domain.FlowTaskRetry{Max: 1}
		def.Tasks["producer"] = producer
	})
	children := newFakeChildren()
	children.failTimes["producer"] = 1 // first attempt fails, second succeeds
	orch := newOrchestrator(fake, children, &fakeEvents{})
	want := testWorktree()
	provisionCalls := provisionerReturning(orch, want)
	calls := settleRecorder(orch, nil)

	orch.Start(context.Background(), "flow-run-1")
	requireCompleted(t, fake)

	assert.Equal(t, 2, *provisionCalls, "the retry re-dispatches through the provisioner")
	assert.Equal(t, 2, children.dispatched("producer"))
	recorded := settledCalls(t, calls)
	require.Len(t, recorded, 1, "only the succeeded attempt settles")
	assert.True(t, recorded[0].merge)
	assert.Nil(t, nodeByHandle(t, fake, "producer").Worktree)
}

// A user cancel discards the running writer's worktree without merging.
func TestCancelDiscardsWorktreeWithoutMerge(t *testing.T) {
	_, fake := isolationDef(t)
	children := newFakeChildren()
	children.blockedHandles["producer"] = true // never settles on its own
	orch := newOrchestrator(fake, children, &fakeEvents{})
	want := testWorktree()
	provisionerReturning(orch, want)
	calls := settleRecorder(orch, nil)

	go func() {
		time.Sleep(30 * time.Millisecond)
		_ = fake.SetCancelRequested(context.Background(), "flow-run-1")
	}()
	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCancelled, waitTerminal(t, fake))

	recorded := settledCalls(t, calls)
	require.Len(t, recorded, 1)
	assert.Equal(t, settleCall{sessionID: "session-1", worktree: *want, merge: false}, recorded[0])
	node := nodeByHandle(t, fake, "producer")
	assert.Equal(t, domain.FlowNodeCancelled, node.TerminalState)
	assert.Nil(t, node.Worktree)
}

// Acceptance evidence reads the writer's worktree, not the canonical workspace:
// the files the child produced are there until the settlement merge lands them.
func TestAcceptanceEvidenceReadsTheWorktree(t *testing.T) {
	_, fake := isolationDef(t)
	nodeByHandle(t, fake, "producer").Acceptance = []domain.FlowAcceptance{
		{File: "outputs/qc.csv", Check: "exists"}}
	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	want := testWorktree()
	provisionerReturning(orch, want)
	settleRecorder(orch, nil)
	var gotWorktree *domain.FlowWorktree
	evidence := newFakeEvidence()
	evidence.files["outputs/qc.csv"] = AcceptanceFile{Size: 4, Regular: true}
	orch.AcceptanceEvidence = func(ctx context.Context, sessionID string, worktree *domain.FlowWorktree) (AcceptanceEvidence, error) {
		gotWorktree = worktree
		return evidence, nil
	}

	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateCompleted, waitTerminal(t, fake))
	assert.Equal(t, want, gotWorktree, "the fold must read the isolated writer's worktree")
	assert.Equal(t, domain.FlowNodeCompleted, nodeByHandle(t, fake, "producer").TerminalState)
}

// crashRecoveryFixture leaves the producer running with a succeeded child and
// the worktree fact, exactly as a crash between dispatch and fold would.
func crashRecoveryFixture(t *testing.T, want *domain.FlowWorktree) (*domain.FlowDefinition, *fakeStore, *fakeChildren, *Orchestrator) {
	t.Helper()
	def, fake := isolationDef(t)
	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	index := nodeByHandle(t, fake, "producer").TaskIndex
	require.NoError(t, fake.UpdateNode(context.Background(), "flow-run-1", NodeUpdate{
		TaskIndex: index, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeRunning, ChildRunID: "child-producer", Worktree: want,
	}))
	children.status["child-producer"] = domain.RunSucceeded
	fake.run.State = domain.FlowStateRunning
	return def, fake, children, orch
}

// Recovery folds a succeeded writer through the same merge, and a replay does
// not merge twice: the terminal node is skipped, and MergeBack itself is
// idempotent for the crash window between merge and checkpoint.
func TestRecoveryMergesSucceededWriterIdempotently(t *testing.T) {
	want := testWorktree()
	def, fake, _, orch := crashRecoveryFixture(t, want)
	calls := settleRecorder(orch, nil)

	require.NoError(t, orch.reconcileCrashedNodes(context.Background(), "flow-run-1", def))
	node := nodeByHandle(t, fake, "producer")
	assert.Equal(t, domain.FlowNodeCompleted, node.TerminalState)
	assert.Nil(t, node.Worktree)
	recorded := settledCalls(t, calls)
	require.Len(t, recorded, 1)
	assert.True(t, recorded[0].merge)

	// Replay: the node is terminal, so the fold (and its merge) is skipped.
	require.NoError(t, orch.reconcileCrashedNodes(context.Background(), "flow-run-1", def))
	assert.Len(t, settledCalls(t, calls), 1, "a replayed recovery must not merge again")
}

// A merge conflict at recovery settles the node failed with the evidence kept,
// the same outcome the live fold produces.
func TestRecoveryMergeFailureKeepsEvidence(t *testing.T) {
	want := testWorktree()
	def, fake, _, orch := crashRecoveryFixture(t, want)
	settleRecorder(orch, errors.New("merge conflict"))

	require.NoError(t, orch.reconcileCrashedNodes(context.Background(), "flow-run-1", def))
	node := nodeByHandle(t, fake, "producer")
	assert.Equal(t, domain.FlowNodeFailed, node.TerminalState)
	assert.Equal(t, "worktree_merge_failed", node.ErrorCode)
	assert.Equal(t, want, node.Worktree)
	assert.Equal(t, domain.FlowStateFailed, fake.run.State)
}

// cancelFoldUnreadableFlowFixture drives foldCompletedCancelTarget into its
// degraded acceptance branch: the writer's child already succeeded when the
// cancel arrives, and the flow row becomes unreadable after cancelRemaining's
// own read (GetRun call 1 succeeds, the fold's call 2 fails).
func cancelFoldUnreadableFlowFixture(t *testing.T, withWorktree bool) (*fakeStore, *Orchestrator, *[]settleCall) {
	t.Helper()
	_, fake := isolationDefWith(t, func(def *domain.FlowDefinition) {
		producer := def.Tasks["producer"]
		producer.Acceptance = []domain.FlowAcceptance{{File: "outputs/qc.csv", Check: "non-empty"}}
		def.Tasks["producer"] = producer
	})
	children := newFakeChildren()
	orch := newOrchestrator(fake, children, &fakeEvents{})
	calls := settleRecorder(orch, nil)

	producer := nodeByHandle(t, fake, "producer")
	upd := NodeUpdate{
		TaskIndex: producer.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeRunning, ChildRunID: "child-producer",
	}
	if withWorktree {
		upd.Worktree = testWorktree()
	}
	require.NoError(t, fake.UpdateNode(context.Background(), "flow-run-1", upd))
	children.status["child-producer"] = domain.RunSucceeded
	fake.getRunFailFrom = 2
	return fake, orch, calls
}

// The cancel-fold degradation (flow row unreadable) must still honor
// completed ⇒ merged for a writer: the merge is attempted, and when it cannot
// land the node says worktree_merge_failed and keeps its worktree evidence
// instead of silently completing unmerged.
func TestCancelFoldUnreadableFlowStillMergesWriterWorktree(t *testing.T) {
	fake, orch, calls := cancelFoldUnreadableFlowFixture(t, true)

	require.NoError(t, orch.cancelRemaining(context.Background(), "flow-run-1"))

	node := nodeByHandle(t, fake, "producer")
	assert.Equal(t, domain.FlowNodeCompleted, node.TerminalState)
	assert.Equal(t, worktreeMergeFailedCode, node.ErrorCode,
		"an unmerged writer must not silently complete under the unfolded code")
	assert.Equal(t, testWorktree(), node.Worktree, "the worktree evidence is kept")
	assert.Empty(t, settledCalls(t, calls), "the session is unresolvable, so the seam is not reached")
}

// A node WITHOUT a worktree keeps the existing degradation unchanged: the
// result survives as completed with cancel_child_completed_unfolded.
func TestCancelFoldUnreadableFlowWithoutWorktreeKeepsUnfoldedCode(t *testing.T) {
	fake, orch, calls := cancelFoldUnreadableFlowFixture(t, false)

	require.NoError(t, orch.cancelRemaining(context.Background(), "flow-run-1"))

	node := nodeByHandle(t, fake, "producer")
	assert.Equal(t, domain.FlowNodeCompleted, node.TerminalState)
	assert.Equal(t, cancelChildCompletedUnfoldedCode, node.ErrorCode)
	assert.Nil(t, node.Worktree)
	assert.Empty(t, settledCalls(t, calls))
}
