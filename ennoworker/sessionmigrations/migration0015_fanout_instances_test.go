package sessionmigrations

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Migration 0015 adds the durable per-instance state of a fan_out task node.
//
// Pinned here because the Go layer scans the column unconditionally (every node
// read, not only fan_out paths), and because per-instance retry depends on it:
// a database that skipped this step would fail every flow node read, and one
// that defaulted to anything but '[]' would make every old node look like it
// already carried instance results.
func TestMigrationFifteenAddsFlowNodeFanOutInstances(t *testing.T) {
	db := openTestDB(t)
	require.NoError(t, Apply(db))

	var notNull int
	var defaultValue sql.NullString
	require.NoError(t, db.QueryRow(
		`SELECT "notnull", dflt_value FROM pragma_table_info('run_agent_flow_nodes') WHERE name='fan_out_instances'`).
		Scan(&notNull, &defaultValue))
	assert.Equal(t, 1, notNull, "fan_out_instances must be NOT NULL so the Go layer scans plain JSON")
	require.True(t, defaultValue.Valid, "fan_out_instances needs a default for pre-existing rows")
	assert.Equal(t, "'[]'", defaultValue.String)

	// A row written before this migration reads as "no instances": an old
	// checkpoint (or a non-fan_out node) never retroactively carries results.
	_, err := db.Exec(`INSERT INTO run_agent_flow_nodes
		(run_id, task_index, handle, terminal_state, created_at)
		VALUES ('run-old', 0, 'producer', 'pending', '2026-11-16T00:00:00Z')`)
	require.NoError(t, err)
	var instances string
	require.NoError(t, db.QueryRow(`SELECT fan_out_instances FROM run_agent_flow_nodes
		WHERE run_id='run-old'`).Scan(&instances))
	assert.Equal(t, "[]", instances)

	// The per-instance checkpoint write the store runs must be accepted.
	_, err = db.Exec(`UPDATE run_agent_flow_nodes SET fan_out_instances=?
		WHERE run_id='run-old' AND task_index=0`,
		`[{"state":"completed","attempt":1,"childRunId":"child-0","outputRef":{"summary":"ok"}}]`)
	require.NoError(t, err)
	require.NoError(t, db.QueryRow(`SELECT fan_out_instances FROM run_agent_flow_nodes
		WHERE run_id='run-old'`).Scan(&instances))
	assert.Contains(t, instances, `"state":"completed"`)
}
