package projection_test

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projection"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A spent outbox row and its ledger entries are collected; a crash-leftover
// un-projected row keeps its ledger entry however old, so its replay stays
// idempotent.
func TestCollectSpentKeepsTheLedgerOfReplayableEvents(t *testing.T) {
	stores, projects, sessions, projectID := setupProjection(t)
	ctx := context.Background()
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: projectID, Title: "Spent"})
	require.NoError(t, err)
	projector := &projection.Projector{Stores: stores, Sessions: sessions}
	processed, err := projector.DrainSession(ctx, session.ID, 100)
	require.NoError(t, err)
	require.Equal(t, 1, processed)

	db, err := sessions.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	var spentID string
	require.NoError(t, db.QueryRow(`SELECT event_id FROM projection_outbox WHERE projected_at IS NOT NULL`).Scan(&spentID))
	// A crash between the projection commit and the projected_at mark: the row is
	// still un-projected and its ledger entry already exists.
	_, err = db.Exec(`INSERT INTO projection_outbox(event_id,event_type,payload_json,created_at)
		VALUES('pending-1','session.upsert','{}','2020-01-01T00:00:00Z')`)
	require.NoError(t, err)
	ledgers := []*sql.DB{stores.Catalog, stores.Usage}
	for _, ledger := range ledgers {
		_, err = ledger.Exec(`INSERT INTO applied_projection_events(event_id,session_id,event_type,applied_at)
			VALUES('pending-1',?,'session.upsert','2020-01-01T00:00:00Z')`, session.ID)
		require.NoError(t, err)
	}

	rebuilder := &projection.Rebuilder{Stores: stores, Projects: projects, Sessions: sessions}
	// now far enough ahead that every row is older than the grace.
	removed, err := rebuilder.CollectSpentProjectionEvents(ctx, time.Now().UTC().Add(48*time.Hour), projection.SpentProjectionGrace)
	require.NoError(t, err)
	assert.Equal(t, int64(1), removed)

	var outboxCount int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM projection_outbox`).Scan(&outboxCount))
	assert.Equal(t, 1, outboxCount, "only the un-projected row survives")
	for _, ledger := range ledgers {
		var n int
		require.NoError(t, ledger.QueryRow(`SELECT COUNT(*) FROM applied_projection_events WHERE event_id=?`, spentID).Scan(&n))
		assert.Equal(t, 0, n, "the spent event's ledger entry is collected")
		require.NoError(t, ledger.QueryRow(`SELECT COUNT(*) FROM applied_projection_events WHERE event_id='pending-1'`).Scan(&n))
		assert.Equal(t, 1, n, "a replayable event keeps its ledger entry")
	}
}

func TestCollectSpentAbortsWhenASessionIsUnreadable(t *testing.T) {
	stores, projects, sessions, projectID := setupProjection(t)
	ctx := context.Background()
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: projectID, Title: "Good"})
	require.NoError(t, err)
	projector := &projection.Projector{Stores: stores, Sessions: sessions}
	_, err = projector.DrainSession(ctx, session.ID, 100)
	require.NoError(t, err)

	broken, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: projectID, Title: "Broken"})
	require.NoError(t, err)
	brokenDB, err := sessions.OpenSession(ctx, broken.ID)
	require.NoError(t, err)
	var seq int
	var name, file string
	require.NoError(t, brokenDB.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file))
	require.NoError(t, os.WriteFile(file, []byte("not a sqlite database"), 0o600))

	fresh := sessionstore.NewManager(projects.Root, projects)
	t.Cleanup(func() { require.NoError(t, fresh.Close()) })
	rebuilder := &projection.Rebuilder{Stores: stores, Projects: projects, Sessions: fresh}
	_, err = rebuilder.CollectSpentProjectionEvents(ctx, time.Now().UTC().Add(48*time.Hour), projection.SpentProjectionGrace)
	require.Error(t, err)

	db, err := sessions.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM projection_outbox WHERE projected_at IS NOT NULL`).Scan(&n))
	assert.Equal(t, 1, n, "the abort must precede any deletion")
}
