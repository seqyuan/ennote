package sessionmigrations

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Migration 0018 adds the fork Idempotency-Key column and its partial unique
// index. The index is the real dedup guard under concurrent retries, so its
// scope is pinned here: (source run, key) unique, keyless runs unrestricted,
// the same key across different source runs independent.
func TestMigrationEighteenAddsForkIdempotency(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, Apply(db))

	var notNull int
	var defaultValue sql.NullString
	require.NoError(t, db.QueryRow(
		`SELECT "notnull", dflt_value FROM pragma_table_info('run_agent_flow') WHERE name='idempotency_key'`).
		Scan(&notNull, &defaultValue))
	assert.Equal(t, 0, notNull, "idempotency_key must be nullable")
	assert.False(t, defaultValue.Valid, "idempotency_key must have no default")

	insert := func(runID, sourceRun string, key any) error {
		_, err := db.Exec(`INSERT INTO run_agent_flow
			(run_id, session_id, project_id, flow_version_id, manifest_digest, state, total_tokens_used,
			 created_at, updated_at, forked_from_run_id, forked_from_task, idempotency_key)
			VALUES (?, 's', 'p', 'g@v1', 'digest', 'pending', 0,
			 '2026-11-30T00:00:00Z', '2026-11-30T00:00:00Z', ?, 'review', ?)`,
			runID, sourceRun, key)
		return err
	}

	require.NoError(t, insert("fork-1", "run-source", "retry-key"))
	assert.Error(t, insert("fork-2", "run-source", "retry-key"),
		"same source run + key must be rejected by the unique index")
	require.NoError(t, insert("fork-3", "run-source", "other-key"))
	require.NoError(t, insert("fork-4", "run-other", "retry-key"),
		"the key is scoped to its source run")

	// Keyless forks are excluded from the index: concurrent independent forks
	// keep working.
	require.NoError(t, insert("fork-5", "run-source", nil))
	require.NoError(t, insert("fork-6", "run-source", nil))

	// A row written before this migration reads NULL (no key), never a default.
	_, err := db.Exec(`INSERT INTO run_agent_flow
		(run_id, session_id, project_id, flow_version_id, manifest_digest, state, total_tokens_used, created_at, updated_at)
		VALUES ('run-old', 's', 'p', 'g@v1', 'digest', 'completed', 0, '2026-11-30T00:00:00Z', '2026-11-30T00:00:00Z')`)
	require.NoError(t, err)
	var key sql.NullString
	require.NoError(t, db.QueryRow(`SELECT idempotency_key FROM run_agent_flow WHERE run_id='run-old'`).Scan(&key))
	assert.False(t, key.Valid)
}
