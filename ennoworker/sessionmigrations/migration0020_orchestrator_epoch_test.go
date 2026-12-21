package sessionmigrations

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Migration 0020 adds the orchestrator write-authority token. Two properties
// matter: a row written before the migration reads as "no owner yet" rather than
// NULL, and the increment is a single statement so two concurrent owners cannot
// be handed the same number.
func TestMigrationTwentyAddsOrchestratorEpoch(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, Apply(db))

	var notNull int
	var defaultValue string
	require.NoError(t, db.QueryRow(
		`SELECT "notnull", dflt_value FROM pragma_table_info('run_agent_flow') WHERE name='orchestrator_epoch'`).
		Scan(&notNull, &defaultValue))
	assert.Equal(t, 1, notNull, "orchestrator_epoch must be NOT NULL so the Go layer scans it unconditionally")
	assert.Equal(t, "0", defaultValue, "a pre-existing row must read as no owner yet, needing no backfill")

	// A row inserted without naming the column takes the default.
	_, err := db.Exec(`INSERT INTO run_agent_flow
		(run_id, session_id, project_id, flow_version_id, manifest_digest, state, total_tokens_used, created_at, updated_at)
		VALUES ('run-old', 's', 'p', 'g@v1', 'digest', 'running', 0, '2026-12-21T00:00:00Z', '2026-12-21T00:00:00Z')`)
	require.NoError(t, err)
	var epoch int64
	require.NoError(t, db.QueryRow(
		`SELECT orchestrator_epoch FROM run_agent_flow WHERE run_id='run-old'`).Scan(&epoch))
	assert.Equal(t, int64(0), epoch)

	// RETURNING hands back the value THIS statement produced, which is what lets
	// two concurrent Starts learn different numbers.
	var first, second int64
	require.NoError(t, db.QueryRow(`UPDATE run_agent_flow SET orchestrator_epoch=orchestrator_epoch+1
		WHERE run_id='run-old' RETURNING orchestrator_epoch`).Scan(&first))
	require.NoError(t, db.QueryRow(`UPDATE run_agent_flow SET orchestrator_epoch=orchestrator_epoch+1
		WHERE run_id='run-old' RETURNING orchestrator_epoch`).Scan(&second))
	assert.Equal(t, int64(1), first)
	assert.Equal(t, int64(2), second)
	assert.NotEqual(t, first, second, "each owner must learn its own number")
}
