package store

import (
	"errors"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// isUniqueViolation reports whether err is SQLite refusing a duplicate key.
//
// The extended result codes answer that directly: SQLITE_CONSTRAINT_UNIQUE
// (2067) for a UNIQUE index — including the partial ones that dedupe idempotent
// requests — and SQLITE_CONSTRAINT_PRIMARYKEY (1555) for a primary key. Nine call
// sites used to ask whether the *message* contained "unique", which made
// idempotency (a retried turn returning the run it already created, a replayed
// delegation group, a raced fork) depend on driver wording. A CHECK or
// foreign-key failure is SQLITE_CONSTRAINT as well, and those are not duplicates,
// so the general constraint code is deliberately not accepted here.
func isUniqueViolation(err error) bool {
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) {
		return false
	}
	switch sqliteErr.Code() {
	case sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
		return true
	default:
		return false
	}
}
