package sessionstore

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupOpenManager(t *testing.T) (*Manager, string, string) {
	t.Helper()
	ctx := context.Background()
	projects := &projectstore.Store{Root: filepath.Join(t.TempDir(), "projects")}
	project, _, err := projects.CreateWithWorkspace(ctx, domain.CreateProjectInput{Name: "p", HostPath: t.TempDir()})
	require.NoError(t, err)
	manager := NewManager(projects.Root, projects)
	t.Cleanup(func() { _ = manager.Close() })
	session, err := manager.Create(ctx, domain.CreateSessionInput{ProjectID: project.ID})
	require.NoError(t, err)
	return manager, project.ID, session.ID
}

type openOutcome struct {
	db  *sql.DB
	err error
}

func TestOpenSessionColdOpenDeduplicatesConcurrentCallers(t *testing.T) {
	// The in-flight window is observed by polling, so on a loaded runner the
	// leader can complete before the first poll sees the registry entry. That
	// is a missed observation, not a dedup failure: retry with a fresh fixture
	// a bounded number of times. A leader that actually errored fails the test
	// immediately with its cause, so a real regression cannot hide in a retry.
	const maxAttempts = 8
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		manager, _, sessionID := setupOpenManager(t)
		ctx := context.Background()

		leader := make(chan openOutcome, 1)
		go func() {
			db, err := manager.OpenSession(ctx, sessionID)
			leader <- openOutcome{db, err}
		}()

		// Catch the in-flight registration, then hold the write-back lock: callers
		// arriving now must queue on the one registered call, not start their own.
		caught := assert.Eventually(t, func() bool {
			manager.mu.Lock()
			defer manager.mu.Unlock()
			return manager.opening[sessionID] != nil
		}, 5*time.Second, 50*time.Microsecond)
		if !caught {
			// Drain the leader so no open stays in flight across the retry, and
			// surface a genuine open error instead of silently retrying it.
			r := <-leader
			require.NoError(t, r.err, "cold open failed before the in-flight window could be observed")
			continue
		}
		manager.mu.Lock()
		if manager.handles[sessionID] == nil {
			require.Len(t, manager.opening, 1)
		}
		const waiters = 8
		results := make(chan openOutcome, waiters)
		for range waiters {
			go func() {
				db, err := manager.OpenSession(ctx, sessionID)
				results <- openOutcome{db, err}
			}()
		}
		manager.mu.Unlock()

		first := <-leader
		require.NoError(t, first.err)
		require.NotNil(t, first.db)
		for range waiters {
			got := <-results
			require.NoError(t, got.err)
			require.Same(t, first.db, got.db)
		}
		manager.mu.Lock()
		require.Empty(t, manager.opening)
		require.Len(t, manager.handles, 1)
		manager.mu.Unlock()
		return
	}
	t.Fatalf("never observed the in-flight open window in %d attempts", maxAttempts)
}

func TestOpenSessionConcurrentFailureSharesErrorAndClearsRegistry(t *testing.T) {
	manager, projectID, sessionID := setupOpenManager(t)
	ctx := context.Background()
	manifestPath := filepath.Join(manager.ProjectsRoot, projectID, "sessions", sessionID, "session.json")
	contents, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath,
		[]byte(strings.Replace(string(contents), sessionID, uuid.NewString(), 1)), 0o600))

	const callers = 16
	errs := make(chan error, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := manager.OpenSession(ctx, sessionID)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.Error(t, err)
		require.Contains(t, err.Error(), "identity does not match")
	}
	manager.mu.Lock()
	require.Empty(t, manager.opening)
	require.Empty(t, manager.handles)
	manager.mu.Unlock()
}
