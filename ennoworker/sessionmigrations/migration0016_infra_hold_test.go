package sessionmigrations

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Migration 0016 adds the durable delay state of an infrastructure-failure hold.
//
// Pinned here because the Go layer scans hold_reason / hold_count unconditionally
// (every node read, not only held nodes), and because the bounded-hold caps
// depend on them surviving a restart: a database that skipped this step would
// fail every flow node read, and one that defaulted hold_count to anything but 0
// would make every old node look like it had already spent hold budget.
func TestMigrationSixteenAddsFlowNodeInfraHold(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, Apply(db))

	for _, col := range []struct {
		name    string
		notNull int
		hasDflt bool
		dflt    string
	}{
		{"resume_at", 0, false, ""},
		{"hold_reason", 1, true, "''"},
		{"hold_count", 1, true, "0"},
		{"hold_started_at", 0, false, ""},
	} {
		var notNull int
		var defaultValue sql.NullString
		require.NoError(t, db.QueryRow(
			`SELECT "notnull", dflt_value FROM pragma_table_info('run_agent_flow_nodes') WHERE name=?`, col.name).
			Scan(&notNull, &defaultValue))
		assert.Equal(t, col.notNull, notNull, "%s notnull", col.name)
		assert.Equal(t, col.hasDflt, defaultValue.Valid, "%s default presence", col.name)
		if col.hasDflt {
			assert.Equal(t, col.dflt, defaultValue.String, "%s default", col.name)
		}
	}

	// A row written before this migration reads as "never held": an old
	// checkpoint never retroactively carries a delay or a spent hold budget.
	_, err := db.Exec(`INSERT INTO run_agent_flow_nodes
		(run_id, task_index, handle, terminal_state, created_at)
		VALUES ('run-old', 0, 'producer', 'pending', '2026-11-16T00:00:00Z')`)
	require.NoError(t, err)
	var resumeAt, holdStartedAt sql.NullString
	var holdReason string
	var holdCount int
	require.NoError(t, db.QueryRow(`SELECT resume_at, hold_reason, hold_count, hold_started_at
		FROM run_agent_flow_nodes WHERE run_id='run-old'`).
		Scan(&resumeAt, &holdReason, &holdCount, &holdStartedAt))
	assert.False(t, resumeAt.Valid)
	assert.False(t, holdStartedAt.Valid)
	assert.Equal(t, "", holdReason)
	assert.Equal(t, 0, holdCount)

	// The hold checkpoint write the store runs must be accepted.
	_, err = db.Exec(`UPDATE run_agent_flow_nodes SET resume_at=?, hold_reason=?, hold_count=?, hold_started_at=?
		WHERE run_id='run-old' AND task_index=0`,
		"2026-11-30T00:00:05Z", "rate_limited", 1, "2026-11-30T00:00:00Z")
	require.NoError(t, err)
	require.NoError(t, db.QueryRow(`SELECT resume_at, hold_reason, hold_count, hold_started_at
		FROM run_agent_flow_nodes WHERE run_id='run-old'`).
		Scan(&resumeAt, &holdReason, &holdCount, &holdStartedAt))
	assert.Equal(t, "2026-11-30T00:00:05Z", resumeAt.String)
	assert.Equal(t, "rate_limited", holdReason)
	assert.Equal(t, 1, holdCount)
	assert.Equal(t, "2026-11-30T00:00:00Z", holdStartedAt.String)
}
