package coordinationmigrations

import (
	"database/sql"
	"embed"

	"github.com/seqyuan/ennote/ennoworker/internal/sqlmigrations"
)

//go:embed *.sql
var FS embed.FS

// Set is the coordination ledger history. coordination.db is an authoritative
// store (not a rebuildable projection): it uses its own prefix and is never
// quarantined/rebuilt. Once 0001 is applied its checksum is pinned, so later
// schema changes append 0002_*.sql rather than editing 0001.
func Set() sqlmigrations.Set {
	return sqlmigrations.Set{Prefix: "coordination", FS: FS, InitialSchemaTables: []string{
		"commitments", "assignments", "leases",
	}}
}

// Apply brings one coordination ledger database to the current schema.
func Apply(db *sql.DB) error {
	return sqlmigrations.Apply(db, Set())
}
