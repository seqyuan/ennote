package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newEventGCFixture(t *testing.T) (*sessionstore.Manager, *projectstore.Store, string) {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	projects := &projectstore.Store{Root: filepath.Join(home, "projects")}
	project, _, err := projects.CreateWithWorkspace(ctx, domain.CreateProjectInput{Name: "GC", HostPath: t.TempDir()})
	require.NoError(t, err)
	sessions := sessionstore.NewManager(projects.Root, projects)
	t.Cleanup(func() { require.NoError(t, sessions.Close()) })
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: project.ID, Title: "GC"})
	require.NoError(t, err)
	return sessions, projects, session.ID
}

func insertRun(t *testing.T, sessions *sessionstore.Manager, sessionID, id, status, createdAt string) {
	t.Helper()
	db, err := sessions.OpenSession(context.Background(), sessionID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO agent_runs
		(id,session_id,run_kind,status,parent_run_id,root_run_id,execution_depth,publish_mode,created_at)
		VALUES (?,?,'delegated_agent',?,?,?,1,'private_to_parent',?)`, id, sessionID, status, id, id, createdAt)
	require.NoError(t, err)
}

func insertEvent(t *testing.T, sessions *sessionstore.Manager, sessionID, runID string, seq int, createdAt string) {
	t.Helper()
	db, err := sessions.OpenSession(context.Background(), sessionID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO run_events(run_id,seq,event_type,payload_json,created_at)
		VALUES (?,?,'message_committed','{}',?)`, runID, seq, createdAt)
	require.NoError(t, err)
}

func eventCount(t *testing.T, sessions *sessionstore.Manager, sessionID, runID string) int {
	t.Helper()
	db, err := sessions.OpenSession(context.Background(), sessionID)
	require.NoError(t, err)
	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM run_events WHERE run_id=?`, runID).Scan(&n))
	return n
}

func TestGCRunEventsCollectsOnlyTerminalOldNonNewest(t *testing.T) {
	sessions, projects, sessionID := newEventGCFixture(t)
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano)
	recent := now.Add(-24 * time.Hour).Format(time.RFC3339Nano)
	mid := now.Add(-2 * 24 * time.Hour).Format(time.RFC3339Nano)
	newest := now.Add(-time.Hour).Format(time.RFC3339Nano)

	insertRun(t, sessions, sessionID, "r-old", "succeeded", old)
	insertEvent(t, sessions, sessionID, "r-old", 1, old)
	insertEvent(t, sessions, sessionID, "r-old", 2, old)
	insertRun(t, sessions, sessionID, "r-live", "running", mid)
	insertEvent(t, sessions, sessionID, "r-live", 1, old)
	insertRun(t, sessions, sessionID, "r-recent", "failed", recent)
	insertEvent(t, sessions, sessionID, "r-recent", 1, recent)
	insertRun(t, sessions, sessionID, "r-newest", "succeeded", newest)
	insertEvent(t, sessions, sessionID, "r-newest", 1, old)

	result, err := gcRunEvents(context.Background(), sessions, projects, now, runEventRetentionWindow)
	require.NoError(t, err)
	assert.Equal(t, 1, result.RunsCollected)
	assert.Equal(t, int64(2), result.EventsRemoved)
	assert.Equal(t, 3, result.RunsKept)
	assert.Equal(t, 0, eventCount(t, sessions, sessionID, "r-old"))
	assert.Equal(t, 1, eventCount(t, sessions, sessionID, "r-live"), "a live run keeps its events")
	assert.Equal(t, 1, eventCount(t, sessions, sessionID, "r-recent"), "a recent terminal run keeps its events")
	assert.Equal(t, 1, eventCount(t, sessions, sessionID, "r-newest"), "the newest run keeps its events")
}

func TestGCRunEventsKeepsAnEventlessTerminalRun(t *testing.T) {
	sessions, projects, sessionID := newEventGCFixture(t)
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano)
	insertRun(t, sessions, sessionID, "r-empty", "succeeded", old)
	insertRun(t, sessions, sessionID, "r-newest", "succeeded", now.Format(time.RFC3339Nano))

	result, err := gcRunEvents(context.Background(), sessions, projects, now, runEventRetentionWindow)
	require.NoError(t, err)
	assert.Equal(t, 0, result.RunsCollected)
	assert.Equal(t, 2, result.RunsKept)
}

// A session whose database cannot be read aborts the whole pass before any
// deletion: acting on partial liveness knowledge is how a live run's events die.
func TestGCRunEventsAbortsWhenASessionIsUnreadable(t *testing.T) {
	sessions, projects, sessionID := newEventGCFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano)
	insertRun(t, sessions, sessionID, "r-old", "succeeded", old)
	insertEvent(t, sessions, sessionID, "r-old", 1, old)
	insertRun(t, sessions, sessionID, "r-newest", "succeeded", now.Format(time.RFC3339Nano))

	// Create a second session in the same project, then corrupt its database file.
	projectList, err := projects.List(ctx)
	require.NoError(t, err)
	require.Len(t, projectList, 1)
	broken, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: projectList[0].ID, Title: "Broken"})
	require.NoError(t, err)
	brokenDB, err := sessions.OpenSession(ctx, broken.ID)
	require.NoError(t, err)
	var seq int
	var name, file string
	require.NoError(t, brokenDB.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file))
	require.NoError(t, os.WriteFile(file, []byte("not a sqlite database"), 0o600))

	// A fresh manager has no cached handle, so opening the corrupted session fails.
	fresh := sessionstore.NewManager(projects.Root, projects)
	t.Cleanup(func() { require.NoError(t, fresh.Close()) })
	_, err = gcRunEvents(ctx, fresh, projects, now, runEventRetentionWindow)
	require.Error(t, err, "an unreadable session must abort the pass")
	assert.Equal(t, 1, eventCount(t, sessions, sessionID, "r-old"),
		"the abort must happen before any deletion, so the collectible run keeps its events")
}
