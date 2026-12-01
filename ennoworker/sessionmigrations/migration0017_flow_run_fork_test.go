package sessionmigrations

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Migration 0017 adds the lineage of a forked meta-Run.
//
// Pinned here because the Go layer scans forked_from_run_id / forked_from_task on
// every run read, and because a run that was not forked must read NULL ("no
// lineage"): a database that skipped this step would fail every flow run read,
// and one that defaulted the columns to a non-NULL value would make every old run
// look like a fork of something.
func TestMigrationSeventeenAddsFlowRunFork(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, Apply(db))

	for _, name := range []string{"forked_from_run_id", "forked_from_task"} {
		var notNull int
		var defaultValue sql.NullString
		require.NoError(t, db.QueryRow(
			`SELECT "notnull", dflt_value FROM pragma_table_info('run_agent_flow') WHERE name=?`, name).
			Scan(&notNull, &defaultValue))
		assert.Equal(t, 0, notNull, "%s must be nullable", name)
		assert.False(t, defaultValue.Valid, "%s must have no default", name)
	}

	// A row written before this migration reads as "not forked": an old run never
	// retroactively carries lineage.
	_, err := db.Exec(`INSERT INTO run_agent_flow
		(run_id, session_id, project_id, flow_version_id, manifest_digest, state, total_tokens_used, created_at, updated_at)
		VALUES ('run-old', 's', 'p', 'g@v1', 'digest', 'completed', 0, '2026-11-17T00:00:00Z', '2026-11-17T00:00:00Z')`)
	require.NoError(t, err)
	var fromRun, fromTask sql.NullString
	require.NoError(t, db.QueryRow(`SELECT forked_from_run_id, forked_from_task
		FROM run_agent_flow WHERE run_id='run-old'`).Scan(&fromRun, &fromTask))
	assert.False(t, fromRun.Valid)
	assert.False(t, fromTask.Valid)

	// The lineage write the fork path runs must be accepted.
	_, err = db.Exec(`UPDATE run_agent_flow SET forked_from_run_id=?, forked_from_task=?
		WHERE run_id='run-old'`, "run-source", "scan")
	require.NoError(t, err)
	require.NoError(t, db.QueryRow(`SELECT forked_from_run_id, forked_from_task
		FROM run_agent_flow WHERE run_id='run-old'`).Scan(&fromRun, &fromTask))
	assert.Equal(t, "run-source", fromRun.String)
	assert.Equal(t, "scan", fromTask.String)
}
