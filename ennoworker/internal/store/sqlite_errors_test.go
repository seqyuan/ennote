package store

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Duplicate-key detection is what makes idempotent paths idempotent: a retried
// turn, a replayed delegation group, a raced fork. Those used to match the text
// "unique" in the driver's message, so the behavior depended on wording. This
// test pins the classification: duplicates are recognized by their extended
// result code, and the other constraint failures — which share the general
// SQLITE_CONSTRAINT code — are not duplicates.
func TestUniqueViolationClassification(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:?_pragma=foreign_keys(1)")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.Exec(`CREATE TABLE t (id TEXT PRIMARY KEY, k TEXT UNIQUE, positive INTEGER NOT NULL CHECK (positive > 0))`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO t VALUES ('a','x',1)`)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE child (t_id TEXT NOT NULL REFERENCES t(id))`)
	require.NoError(t, err)

	cases := []struct {
		name string
		stmt string
	}{
		{name: "primary key", stmt: `INSERT INTO t VALUES ('a','y',1)`},
		{name: "unique column", stmt: `INSERT INTO t VALUES ('b','x',1)`},
		{name: "check", stmt: `INSERT INTO t VALUES ('c','z',0)`},
		{name: "foreign key", stmt: `INSERT INTO child VALUES ('missing')`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := db.Exec(testCase.stmt)
			require.Error(t, err)
			want := testCase.name == "primary key" || testCase.name == "unique column"
			assert.Equal(t, want, isUniqueViolation(err), "err = %v", err)
			// Wrapping must not hide the classification: callers unwrap.
			assert.Equal(t, want, isUniqueViolation(fmt.Errorf("insert: %w", err)))
		})
	}

	assert.False(t, isUniqueViolation(errors.New("UNIQUE constraint failed: t.k")),
		"a message that happens to say unique is not a classified error")
}
