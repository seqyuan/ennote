package sessionstore_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Manager keeps one SQLite handle per Session, and a long-lived Worker sees
// every Session the user has ever visited. These tests pin the two bounds that
// keep that from growing without limit: the connection goes cold on its own, and
// the sweep then drops the handle — but only when it can prove nothing else is
// using it.

// sweepClock is a movable clock the Manager reads, so "an hour later" is a
// decision rather than a sleep. require.Eventually polls from another goroutine,
// hence the mutex.
type sweepClock struct {
	mu  sync.Mutex
	now time.Time
}

func newSweepClock() *sweepClock {
	return &sweepClock{now: fixedNow()}
}

func (c *sweepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *sweepClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func createSession(t *testing.T, manager *sessionstore.Manager, projectID, title string) *domain.Session {
	t.Helper()
	session, err := manager.Create(context.Background(), domain.CreateSessionInput{ProjectID: projectID, Title: title})
	require.NoError(t, err)
	return session
}

func TestSweepReleasesColdHandles(t *testing.T) {
	manager, _, projectID := setupManager(t)
	manager.IdleHandleTTL = 40 * time.Millisecond
	clock := newSweepClock()
	manager.Now = clock.Now
	ctx := context.Background()

	session := createSession(t, manager, projectID, "cold")
	db, err := manager.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, 1, manager.OpenHandleCount())

	require.Eventually(t, func() bool { return db.Stats().OpenConnections == 0 }, 5*time.Second, 5*time.Millisecond,
		"the idle connection must close on its own, releasing the Session's descriptors")
	clock.Advance(time.Hour)
	assert.Equal(t, 1, manager.SweepHandles())
	assert.Zero(t, manager.OpenHandleCount())
	assert.Error(t, db.Ping(), "a swept handle is closed, not merely forgotten")

	// The Session is still usable: the next open re-reads the file and its DSN
	// reapplies the pragmas no code has to rerun.
	reopened, err := manager.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	var tables int
	require.NoError(t, reopened.QueryRow(`SELECT COUNT(*) FROM session_store_metadata WHERE singleton=1`).Scan(&tables))
	assert.Equal(t, 1, tables)
}

func TestSweepKeepsHandlesWithLiveWork(t *testing.T) {
	manager, _, projectID := setupManager(t)
	manager.IdleHandleTTL = 40 * time.Millisecond
	clock := newSweepClock()
	manager.Now = clock.Now
	ctx := context.Background()

	session := createSession(t, manager, projectID, "busy")
	db, err := manager.OpenSession(ctx, session.ID)
	require.NoError(t, err)

	// A Run parked on an approval queries nothing for hours while its executor
	// keeps the handle, so the Run table — not the connection — decides.
	runs := &store.RunRepo{DB: db}
	submission, err := runs.SubmitTurn(ctx, domain.SubmitTurnInput{
		SessionID: session.ID, ClientRequestID: "sweep-live", Text: "work",
	})
	require.NoError(t, err)

	require.Eventually(t, func() bool { return db.Stats().OpenConnections == 0 }, 5*time.Second, 5*time.Millisecond)
	clock.Advance(time.Hour)
	assert.Zero(t, manager.SweepHandles(), "a Session with a live Run must never be swept")
	assert.Equal(t, 1, manager.OpenHandleCount())

	// Once the work is over the same handle becomes collectable.
	require.NoError(t, runs.Cancel(ctx, submission.Run.ID))
	require.Eventually(t, func() bool { return db.Stats().OpenConnections == 0 }, 5*time.Second, 5*time.Millisecond)
	clock.Advance(time.Hour)
	assert.Equal(t, 1, manager.SweepHandles())
	assert.Zero(t, manager.OpenHandleCount())
}

func TestSweepSkipsHandlesInUse(t *testing.T) {
	manager, _, projectID := setupManager(t)
	manager.IdleHandleTTL = 40 * time.Millisecond
	clock := newSweepClock()
	manager.Now = clock.Now
	ctx := context.Background()

	session := createSession(t, manager, projectID, "in-use")
	db, err := manager.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	holder, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()

	clock.Advance(time.Hour)
	assert.Zero(t, manager.SweepHandles(), "a handle with a connection checked out is in use")
	assert.Equal(t, 1, manager.OpenHandleCount())
}

func TestReleaseSessionDropsIdleConnectionAndKeepsHandleUsable(t *testing.T) {
	manager, _, projectID := setupManager(t)
	ctx := context.Background()
	session := createSession(t, manager, projectID, "archived")
	db, err := manager.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, 1, db.Stats().OpenConnections)

	manager.ReleaseSession(session.ID)
	require.Eventually(t, func() bool { return db.Stats().OpenConnections == 0 }, 5*time.Second, 5*time.Millisecond,
		"releasing must return the descriptors instead of waiting for the idle timeout")

	// Released, not closed: anything still holding the handle keeps working.
	var sessions int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE id=?`, session.ID).Scan(&sessions))
	assert.Equal(t, 1, sessions)
	assert.Equal(t, 1, manager.OpenHandleCount())
}

func TestSweepIgnoresSessionsItCannotInspect(t *testing.T) {
	manager, _, projectID := setupManager(t)
	manager.IdleHandleTTL = 40 * time.Millisecond
	clock := newSweepClock()
	manager.Now = clock.Now
	ctx := context.Background()

	session := createSession(t, manager, projectID, "unreadable")
	db, err := manager.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	// Break the table the liveness query reads: a sweep must treat "cannot tell"
	// as "still live" rather than close work it cannot see.
	_, err = db.Exec(`DROP TABLE agent_runs`)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return db.Stats().OpenConnections == 0 }, 5*time.Second, 5*time.Millisecond)
	clock.Advance(time.Hour)
	assert.Zero(t, manager.SweepHandles())
	assert.Equal(t, 1, manager.OpenHandleCount())
}
