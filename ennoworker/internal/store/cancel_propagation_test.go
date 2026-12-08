package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupParentWithChild(t *testing.T) (*store.RunRepo, *store.DelegationRepo, *domain.TurnSubmission, string) {
	t.Helper()
	repo, submission := setupSubmittedRun(t, "cancel-parent")
	ctx := context.Background()
	delegations := &store.DelegationRepo{DB: repo.DB,
		Policies: &fileconfig.PolicyStore{Path: filepath.Join(t.TempDir(), "config", "policies.json")}}
	runs := &store.RunRepo{DB: repo.DB}
	_, err := runs.Claim(ctx, submission.Run.ID)
	require.NoError(t, err)
	group, err := delegations.CreateGroup(ctx, store.CreateDelegationGroupInput{
		ParentRunID: submission.Run.ID, ParentToolCallID: "c", Strategy: domain.DelegationStrategySingle,
		Items: []store.CreateDelegationItemInput{explorerItem()},
	})
	require.NoError(t, err)
	items, err := delegations.ListItems(ctx, group.ID)
	require.NoError(t, err)
	child, err := delegations.CreateChildRun(ctx, store.CreateChildRunInput{
		ParentRunID: submission.Run.ID, ItemID: items[0].ID, SessionID: submission.Run.SessionID,
	})
	require.NoError(t, err)
	return runs, delegations, submission, child.ID
}

func TestParentCannotSucceedWithOwnedChildren(t *testing.T) {
	runs, _, _, childID := setupParentWithChild(t)
	ctx := context.Background()
	_, err := runs.Claim(ctx, childID)
	require.NoError(t, err)
	err = runs.Succeed(ctx, runsMustGetParentID(t, runs, childID))
	require.Error(t, err, "parent must not succeed while a child is running")
	err = runs.FinalizeSuccess(ctx, runsMustGetParentID(t, runs, childID), domain.RunOutput{Messages: []domain.ChatMessage{{
		Role: domain.RoleAssistant, Content: []domain.ContentBlock{{Kind: domain.ContentText, Text: "x"}},
	}}})
	require.Error(t, err, "parent must not finalize while a child is running")
}

func runsMustGetParentID(t *testing.T, runs *store.RunRepo, childID string) string {
	t.Helper()
	parent, err := runs.ParentOfRun(context.Background(), childID)
	require.NoError(t, err)
	require.NotEmpty(t, parent)
	return parent
}

func TestParentCancelPropagatesToChildrenAndGroup(t *testing.T) {
	runs, delegations, submission, childID := setupParentWithChild(t)
	ctx := context.Background()
	parentID := runsMustGetParentID(t, runs, childID)

	// Park the child on a pending tool approval so the parent cancel has to
	// settle child-owned approval and attention rows, not just its status.
	_, err := runs.Claim(ctx, childID)
	require.NoError(t, err)
	approvals := &store.ApprovalRepo{DB: runs.DB}
	request, err := approvals.Suspend(ctx, childID, 1, 2, "child-approval-digest",
		json.RawMessage(`{"version":1}`), approvalItems(), nil)
	require.NoError(t, err)

	require.NoError(t, runs.Cancel(ctx, parentID))

	var childStatus, parentStatus string
	require.NoError(t, runs.DB.QueryRow(`SELECT status FROM agent_runs WHERE id=?`, childID).Scan(&childStatus))
	require.NoError(t, runs.DB.QueryRow(`SELECT status FROM agent_runs WHERE id=?`, parentID).Scan(&parentStatus))
	assert.Equal(t, "cancelled", childStatus)
	assert.Equal(t, "cancelled", parentStatus)

	items, err := delegations.ListItems(ctx, "does-not-matter")
	_ = items
	_ = err
	// The group and its item must be cancelled via the parent relationship.
	var itemStatus string
	require.NoError(t, runs.DB.QueryRow(`SELECT status FROM delegation_items WHERE child_run_id=?`, childID).Scan(&itemStatus))
	assert.Equal(t, "cancelled", itemStatus)
	var groupStatus string
	require.NoError(t, runs.DB.QueryRow(`SELECT status FROM delegation_groups WHERE parent_run_id=?`, parentID).Scan(&groupStatus))
	assert.Equal(t, "cancelled", groupStatus)

	// The child must reach cancelled through the same transactional terminal
	// cleanup the child's own Cancel would run: no pending attention, every
	// pending approval cancelled, and a run_cancelled event.
	var pendingAttention int
	require.NoError(t, runs.DB.QueryRow(
		`SELECT COUNT(*) FROM attention_items WHERE session_id=? AND status='pending'`, submission.Run.SessionID).Scan(&pendingAttention))
	assert.Zero(t, pendingAttention, "child approval attention must be resolved by the parent cancel")
	var approvalStatus string
	require.NoError(t, runs.DB.QueryRow(`SELECT status FROM tool_approval_requests WHERE id=?`, request.ID).Scan(&approvalStatus))
	assert.Equal(t, string(domain.ApprovalCancelled), approvalStatus)
	var childCancelEvents, parentCancelEvents int
	require.NoError(t, runs.DB.QueryRow(
		`SELECT COUNT(*) FROM run_events WHERE run_id=? AND event_type='run_cancelled'`, childID).Scan(&childCancelEvents))
	require.NoError(t, runs.DB.QueryRow(
		`SELECT COUNT(*) FROM run_events WHERE run_id=? AND event_type='run_cancelled'`, parentID).Scan(&parentCancelEvents))
	assert.Equal(t, 1, childCancelEvents, "child cancel must be announced on the child event stream")
	assert.Equal(t, 1, parentCancelEvents)

	// Cancelling again is idempotent: no duplicate terminal events, no new
	// work to clean up.
	require.NoError(t, runs.Cancel(ctx, parentID))
	require.NoError(t, runs.DB.QueryRow(
		`SELECT COUNT(*) FROM run_events WHERE run_id=? AND event_type='run_cancelled'`, childID).Scan(&childCancelEvents))
	require.NoError(t, runs.DB.QueryRow(
		`SELECT COUNT(*) FROM run_events WHERE run_id=? AND event_type='run_cancelled'`, parentID).Scan(&parentCancelEvents))
	assert.Equal(t, 1, childCancelEvents)
	assert.Equal(t, 1, parentCancelEvents)
}

// TestCancelIsAtomicAcrossParentAndChildren pins the single-transaction rule: the
// children and the parent are one settlement. Before, children were committed
// first and the parent terminalized in a second transaction, so a parent that
// could not transition left every child cancelled while it kept its own status —
// a state only the startup recovery could untangle.
func TestCancelIsAtomicAcrossParentAndChildren(t *testing.T) {
	runs, _, _, childID := setupParentWithChild(t)
	ctx := context.Background()
	parentID := runsMustGetParentID(t, runs, childID)

	// A parent that already terminalized cannot transition to cancelled. Reach it
	// with raw SQL so the test does not depend on the repo allowing it.
	_, err := runs.DB.Exec(`UPDATE agent_runs SET status='succeeded', finished_at='2026-01-01T00:00:00Z' WHERE id=?`, parentID)
	require.NoError(t, err)

	require.Error(t, runs.Cancel(ctx, parentID), "a succeeded parent cannot be cancelled")

	var childStatus, parentStatus string
	require.NoError(t, runs.DB.QueryRow(`SELECT status FROM agent_runs WHERE id=?`, childID).Scan(&childStatus))
	require.NoError(t, runs.DB.QueryRow(`SELECT status FROM agent_runs WHERE id=?`, parentID).Scan(&parentStatus))
	assert.Equal(t, "queued", childStatus, "the child must not be settled when the parent half fails")
	assert.Equal(t, "succeeded", parentStatus)

	var childEvents int
	require.NoError(t, runs.DB.QueryRow(`SELECT COUNT(*) FROM run_events WHERE run_id=? AND event_type='run_cancelled'`, childID).Scan(&childEvents))
	assert.Zero(t, childEvents, "no child cancellation event may survive the rollback")

	// The same parent still settles as expected once it is in a cancellable
	// state, so the guard above did not just disable propagation.
	_, err = runs.DB.Exec(`UPDATE agent_runs SET status='running', finished_at=NULL WHERE id=?`, parentID)
	require.NoError(t, err)
	require.NoError(t, runs.Cancel(ctx, parentID))

	require.NoError(t, runs.DB.QueryRow(`SELECT status FROM agent_runs WHERE id=?`, childID).Scan(&childStatus))
	require.NoError(t, runs.DB.QueryRow(`SELECT status FROM agent_runs WHERE id=?`, parentID).Scan(&parentStatus))
	assert.Equal(t, "cancelled", childStatus)
	assert.Equal(t, "cancelled", parentStatus)
}

// TestCancelReachesGrandchildren pins the fix for cancellation that stopped at
// the first generation. A child parks in waiting_children while its own children
// run, so the old single-generation query matched nothing: the grandchild kept
// executing, and settling it moved the child back to queued — the tree resumed
// and kept billing after the user asked it to stop.
//
// The grandchild is seeded directly: a delegated agent cannot open a delegation
// group of its own in this product (agentflow task runs are the real grandchild
// path), and what this test is about is the tree walk, not how the third level
// came to exist.
func TestCancelReachesGrandchildren(t *testing.T) {
	runs, _, submission, childID := setupParentWithChild(t)
	ctx := context.Background()
	rootID := runsMustGetParentID(t, runs, childID)
	grandchildID := insertQueuedGrandchildRun(t, runs.DB, submission.Run.SessionID, childID, rootID)

	require.Equal(t, domain.RunWaitingChildren, runStatusOf(t, runs.DB, rootID),
		"precondition: the root waits on its children")
	require.Equal(t, domain.RunQueued, runStatusOf(t, runs.DB, childID))
	require.Equal(t, domain.RunQueued, runStatusOf(t, runs.DB, grandchildID))

	require.NoError(t, runs.Cancel(ctx, rootID))

	for name, runID := range map[string]string{"root": rootID, "child": childID, "grandchild": grandchildID} {
		assert.Equal(t, domain.RunCancelled, runStatusOf(t, runs.DB, runID), "%s must be cancelled", name)
		var events int
		require.NoError(t, runs.DB.QueryRow(
			`SELECT COUNT(*) FROM run_events WHERE run_id=? AND event_type='run_cancelled'`, runID).Scan(&events))
		assert.Equal(t, 1, events, "%s must announce its cancellation", name)
	}

	// Nothing in the tree may stay schedulable: the whole point of the walk is
	// that no run under the cancelled root survives in a live status.
	var live int
	require.NoError(t, runs.DB.QueryRow(`SELECT COUNT(*) FROM agent_runs WHERE root_run_id=? AND status IN `+
		"('queued','running','waiting_for_approval','waiting_delegation_admission','waiting_children')", rootID).Scan(&live))
	assert.Zero(t, live, "cancel must leave no non-terminal Run in the tree")

	// Delegation bookkeeping for the child generation travels with it.
	var itemStatus, attemptStatus, groupStatus string
	require.NoError(t, runs.DB.QueryRow(`SELECT status FROM delegation_items WHERE child_run_id=?`, childID).Scan(&itemStatus))
	require.NoError(t, runs.DB.QueryRow(`SELECT status FROM delegation_item_attempts WHERE child_run_id=?`, childID).Scan(&attemptStatus))
	require.NoError(t, runs.DB.QueryRow(`SELECT status FROM delegation_groups WHERE parent_run_id=?`, rootID).Scan(&groupStatus))
	assert.Equal(t, "cancelled", itemStatus)
	assert.Equal(t, "cancelled", attemptStatus)
	assert.Equal(t, "cancelled", groupStatus)
}

// TestCancelReachesGrandchildOfWaitingChild covers the exact shape the old query
// missed: the child is already parked in waiting_children, which the
// single-generation status list did not match.
func TestCancelReachesGrandchildOfWaitingChild(t *testing.T) {
	runs, _, submission, childID := setupParentWithChild(t)
	ctx := context.Background()
	rootID := runsMustGetParentID(t, runs, childID)
	grandchildID := insertQueuedGrandchildRun(t, runs.DB, submission.Run.SessionID, childID, rootID)
	_, err := runs.DB.Exec(`UPDATE agent_runs SET status='waiting_children' WHERE id=?`, childID)
	require.NoError(t, err)

	require.NoError(t, runs.Cancel(ctx, rootID))

	for name, runID := range map[string]string{"root": rootID, "child": childID, "grandchild": grandchildID} {
		assert.Equal(t, domain.RunCancelled, runStatusOf(t, runs.DB, runID), "%s must be cancelled", name)
	}
}

// TestParentCannotSucceedWhileAChildWaits pins the other half of the same
// invariant: liveness is five statuses everywhere. A child parked in
// waiting_children is going to resume, so the parent may not settle out from
// under it.
func TestParentCannotSucceedWhileAChildWaits(t *testing.T) {
	runs, _, _, childID := setupParentWithChild(t)
	ctx := context.Background()
	parentID := runsMustGetParentID(t, runs, childID)
	// The parent is waiting on the group the helper created; put it back to
	// running so the only thing standing between it and succeeded is the guard.
	_, err := runs.DB.Exec(`UPDATE agent_runs SET status='running' WHERE id=?`, parentID)
	require.NoError(t, err)
	_, err = runs.DB.Exec(`UPDATE agent_runs SET status='waiting_children' WHERE id=?`, childID)
	require.NoError(t, err)

	err = runs.Succeed(ctx, parentID)
	require.Error(t, err, "a parent must not succeed while a child is parked in waiting_children")
	require.Contains(t, err.Error(), "non-terminal children")
}

func runStatusOf(t *testing.T, db *sql.DB, runID string) domain.RunStatus {
	t.Helper()
	var status domain.RunStatus
	require.NoError(t, db.QueryRow(`SELECT status FROM agent_runs WHERE id=?`, runID).Scan(&status))
	return status
}

func insertQueuedGrandchildRun(t *testing.T, db *sql.DB, sessionID, parentRunID, rootRunID string) string {
	t.Helper()
	runID := uuid.NewString()
	_, err := db.Exec(`INSERT INTO agent_runs
		(id,session_id,run_kind,status,parent_run_id,root_run_id,execution_depth,publish_mode,created_at)
		VALUES (?,?,'delegated_agent','queued',?,?,2,'private_to_parent','2026-12-07T00:00:00Z')`,
		runID, sessionID, parentRunID, rootRunID)
	require.NoError(t, err)
	return runID
}
