package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// childWorktreeDB is the minimal schema WorktreeForChild reads: the frozen
// assignment on the delegation item joined through its attempt's child run id.
func childWorktreeDB(t *testing.T, childRunID string, worktree *domain.FlowWorktree) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", t.TempDir()+"/session.db")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.Exec(`CREATE TABLE delegation_items (id TEXT PRIMARY KEY, worktree_json TEXT NOT NULL DEFAULT '');
		CREATE TABLE delegation_item_attempts (item_id TEXT, child_run_id TEXT);`)
	require.NoError(t, err)
	if worktree != nil {
		raw, err := json.Marshal(worktree)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO delegation_items (id, worktree_json) VALUES ('item-1', ?)`, string(raw))
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO delegation_item_attempts (item_id, child_run_id) VALUES ('item-1', ?)`, childRunID)
		require.NoError(t, err)
	}
	return db
}

// The executor's root swap is pinned at the same boundary the acceptance
// lookup is: a worktree assignment requires bubblewrap, swaps the execution
// root to the worktree, and sets the narrowed git binds; no assignment keeps
// the canonical root untouched.
func TestChildWorktreeRootSwapAndSandboxRejection(t *testing.T) {
	sessions, projects, session, canonical := initGitProject(t, true)
	ctx := context.Background()
	homeDir := t.TempDir()
	provision := flowWorktreeProvisioner(sessions, projects, homeDir, "bwrap")
	wt, err := provision(ctx, session.ID, "flow-run-1", &domain.RunAgentFlowNode{Handle: "producer"})
	require.NoError(t, err)
	require.NotNil(t, wt)
	db := childWorktreeDB(t, "child-1", wt)

	// SandboxNone cannot narrow the shared gitdir binds: fail closed with the
	// coded error the executor surfaces, never a silent canonical fallback.
	_, _, err = childWorktreeRoot(ctx, db, "none", "child-1", canonical)
	require.Error(t, err)
	assert.Equal(t, domain.ErrorInvocationTargetInvalid, domain.ErrorCodeOf(err))

	// bwrap swaps the execution root and carries the narrowed binds.
	root, mount, err := childWorktreeRoot(ctx, db, "bwrap", "child-1", canonical)
	require.NoError(t, err)
	assert.Equal(t, wt.Root, root, "the execution root is the worktree")
	require.NotNil(t, mount, "the narrowed git binds are set")
	assert.Equal(t, canonical+"/.git", mount.CommonDir)
}

// A child without an assignment keeps the canonical root and no git binds —
// the shared-workspace path is untouched by isolation.
func TestChildWorktreeRootWithoutAssignmentKeepsCanonical(t *testing.T) {
	db := childWorktreeDB(t, "child-1", nil)
	root, mount, err := childWorktreeRoot(context.Background(), db, "none", "child-1", "/canonical")
	require.NoError(t, err)
	assert.Equal(t, "/canonical", root)
	assert.Nil(t, mount)
}
