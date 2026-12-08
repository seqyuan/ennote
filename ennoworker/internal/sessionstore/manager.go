package sessionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/sessionmigrations"
	_ "modernc.org/sqlite"
)

type handle struct {
	projectID string
	path      string
	db        *sql.DB
	lastUsed  time.Time
}

const (
	// DefaultIdleHandleTTL is how long a Session database's connection may sit
	// unused before the pool closes it. Every open Session holds three file
	// descriptors — the database, its write-ahead log, and its shared-memory
	// index — and a long-lived Worker opens a Session for every one the user has
	// ever visited, so without a bound the count only grows.
	DefaultIdleHandleTTL = 5 * time.Minute
	// sweepInterval throttles the opportunistic sweep that runs after an open: it
	// walks every handle, and a busy Worker opens Sessions constantly.
	sweepInterval = time.Minute
	// maxSweepsPerPass bounds what one sweep costs the request that triggered it.
	// Each candidate needs a liveness query, and a Worker returning from an idle
	// afternoon could otherwise pay for hundreds of them in one open. Sweeps are
	// frequent enough that the rest follow shortly.
	maxSweepsPerPass = 8
)

// sessionOpen is one in-flight cold open. Waiters block on done instead of
// repeating the file I/O, then read the winner's handle (or error).
type sessionOpen struct {
	done chan struct{}
	err  error
}

type Manager struct {
	ProjectsRoot string
	Projects     *projectstore.Store
	Now          func() time.Time

	// IdleHandleTTL bounds how long an open Session database may sit unused before
	// its connection is closed; zero means DefaultIdleHandleTTL.
	IdleHandleTTL time.Duration

	mu        sync.Mutex
	handles   map[string]*handle
	opening   map[string]*sessionOpen
	index     map[string]string
	owners    map[string]string
	listCache map[string][]domain.Session
	lastSweep time.Time
}

func NewManager(projectsRoot string, projects *projectstore.Store) *Manager {
	return &Manager{
		ProjectsRoot: projectsRoot, Projects: projects,
		handles: map[string]*handle{}, opening: map[string]*sessionOpen{},
		index: map[string]string{}, owners: map[string]string{},
		listCache: map[string][]domain.Session{},
	}
}

func (m *Manager) Create(ctx context.Context, input domain.CreateSessionInput) (*domain.Session, error) {
	if _, err := uuid.Parse(input.ProjectID); err != nil {
		return nil, fmt.Errorf("invalid project id %q", input.ProjectID)
	}
	if m.Projects != nil {
		project, err := m.Projects.FindByID(ctx, input.ProjectID)
		if err != nil {
			return nil, err
		}
		if project == nil {
			return nil, fmt.Errorf("project not found: %s", input.ProjectID)
		}
	}
	now := m.now()
	sessionID := uuid.NewString()
	branchID := uuid.NewString()
	title := input.Title
	if title == "" {
		title = "New Session"
	}
	sessionsDir := filepath.Join(m.ProjectsRoot, input.ProjectID, "sessions")
	if err := os.MkdirAll(sessionsDir, 0o700); err != nil {
		return nil, fmt.Errorf("create sessions directory: %w", err)
	}
	temporary, err := os.MkdirTemp(sessionsDir, ".session-*")
	if err != nil {
		return nil, fmt.Errorf("create session temp directory: %w", err)
	}
	defer os.RemoveAll(temporary)
	if err := os.Chmod(temporary, 0o700); err != nil {
		return nil, err
	}
	for _, directory := range []string{
		filepath.Join(temporary, "artifacts"),
		filepath.Join(temporary, "snapshots"),
		filepath.Join(temporary, "snapshots", "skills"),
	} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			return nil, err
		}
	}
	manifest := Manifest{
		SchemaVersion: ManifestSchemaVersion, SessionID: sessionID,
		ProjectID: input.ProjectID, CreatedAt: now,
	}
	if err := writeManifest(filepath.Join(temporary, "session.json"), manifest); err != nil {
		return nil, fmt.Errorf("write session manifest: %w", err)
	}
	databasePath := filepath.Join(temporary, "session.db")
	if err := seedFromTemplate(databasePath); err != nil {
		return nil, err
	}
	db, err := openDatabase(databasePath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := migrate(db); err != nil {
		return nil, err
	}
	timestamp := now.Format(time.RFC3339Nano)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_store_metadata
		(singleton,session_id,project_id,schema_version,created_at) VALUES(1,?,?,?,?)`,
		sessionID, input.ProjectID, ManifestSchemaVersion, timestamp); err != nil {
		return nil, fmt.Errorf("write session metadata: %w", err)
	}
	var defaultAgent, defaultModel, compactionPolicy any
	if input.DefaultAgentProfileID != nil {
		defaultAgent = *input.DefaultAgentProfileID
	}
	if input.DefaultModelProfileID != nil {
		defaultModel = *input.DefaultModelProfileID
	}
	if input.CompactionPolicyProfileID != nil {
		compactionPolicy = *input.CompactionPolicyProfileID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sessions
		(id,project_id,title,status,mode,active_leaf_message_id,active_branch_id,
		 default_agent_profile_id,default_model_profile_id,compaction_policy_profile_id,
		 source_session_id,source_message_id,created_at,updated_at)
		 VALUES(?,?,?,'active','hosted',NULL,NULL,?,?,?,?,?,?,?)`,
		sessionID, input.ProjectID, title, defaultAgent, defaultModel, compactionPolicy,
		input.SourceSessionID, input.SourceMessageID, timestamp, timestamp); err != nil {
		return nil, fmt.Errorf("create session row: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_branches
		(id,session_id,label,created_at,updated_at) VALUES(?,?,'Main',?,?)`,
		branchID, sessionID, timestamp, timestamp); err != nil {
		return nil, fmt.Errorf("create main branch: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET active_branch_id=? WHERE id=?`, branchID, sessionID); err != nil {
		return nil, fmt.Errorf("activate main branch: %w", err)
	}
	projectionPayload, err := json.Marshal(map[string]string{
		"sessionId": sessionID, "projectId": input.ProjectID, "title": title,
		"status": "active", "createdAt": timestamp, "updatedAt": timestamp,
	})
	if err != nil {
		return nil, fmt.Errorf("encode session projection: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO projection_outbox
		(event_id,event_type,payload_json,created_at) VALUES(?,?,?,?)`, uuid.NewString(),
		"session.upsert", string(projectionPayload), timestamp); err != nil {
		return nil, fmt.Errorf("queue session projection: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit session creation: %w", err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return nil, fmt.Errorf("checkpoint new session: %w", err)
	}
	if err := db.Close(); err != nil {
		return nil, err
	}
	if err := syncDirectory(temporary); err != nil {
		return nil, err
	}
	final := filepath.Join(sessionsDir, sessionID)
	if err := os.Rename(temporary, final); err != nil {
		return nil, fmt.Errorf("publish session directory: %w", err)
	}
	if err := syncDirectory(sessionsDir); err != nil {
		return nil, err
	}

	m.mu.Lock()
	m.index[sessionID] = input.ProjectID
	m.mu.Unlock()
	m.InvalidateProject(input.ProjectID)
	return &domain.Session{
		ID: sessionID, ProjectID: input.ProjectID, Title: title, Status: "active",
		Mode: domain.SessionModeHosted, ActiveBranchID: &branchID,
		DefaultAgentProfileID:     input.DefaultAgentProfileID,
		DefaultModelProfileID:     input.DefaultModelProfileID,
		CompactionPolicyProfileID: input.CompactionPolicyProfileID,
		SourceSessionID:           input.SourceSessionID, SourceMessageID: input.SourceMessageID,
		CreatedAt: now, UpdatedAt: now,
	}, nil
}

func (m *Manager) SessionPath(sessionID string) (string, error) {
	if _, err := uuid.Parse(sessionID); err != nil {
		return "", fmt.Errorf("invalid session id %q", sessionID)
	}
	_, path, err := m.locate(sessionID)
	return path, err
}

// The lock covers only the handle table and the in-flight open registry.
// locate/seed/open/migrate/scanTail run unlocked so one slow cold open cannot
// block every other session; concurrent opens of the same session share one
// in-flight call, and the winner re-checks the table before writing back.
func (m *Manager) OpenSession(ctx context.Context, sessionID string) (*sql.DB, error) {
	if _, err := uuid.Parse(sessionID); err != nil {
		return nil, fmt.Errorf("invalid session id %q", sessionID)
	}
	for {
		m.mu.Lock()
		if existing := m.handles[sessionID]; existing != nil {
			existing.lastUsed = m.now()
			m.mu.Unlock()
			return existing.db, nil
		}
		if pending := m.opening[sessionID]; pending != nil {
			m.mu.Unlock()
			<-pending.done
			if pending.err != nil {
				return nil, pending.err
			}
			continue
		}
		pending := &sessionOpen{done: make(chan struct{})}
		m.opening[sessionID] = pending
		m.mu.Unlock()

		opened, err := m.openSessionFile(ctx, sessionID)

		m.mu.Lock()
		delete(m.opening, sessionID)
		var db *sql.DB
		if err == nil {
			if existing := m.handles[sessionID]; existing != nil {
				opened.db.Close()
				existing.lastUsed = m.now()
				db = existing.db
			} else {
				m.applyHandlePolicy(opened.db)
				opened.lastUsed = m.now()
				m.handles[sessionID] = opened
				db = opened.db
			}
		}
		pending.err = err
		m.mu.Unlock()
		close(pending.done)
		m.maybeSweep()
		return db, err
	}
}

// openSessionFile is the unlocked cold-open phase: directory location, manifest
// and database identity checks, template seed, migrations, and tail scan.
func (m *Manager) openSessionFile(ctx context.Context, sessionID string) (*handle, error) {
	projectID, path, err := m.locate(sessionID)
	if err != nil {
		return nil, err
	}
	manifest, err := readManifest(filepath.Join(path, "session.json"))
	if err != nil {
		return nil, err
	}
	if manifest.SessionID != sessionID || manifest.ProjectID != projectID {
		return nil, fmt.Errorf("session manifest identity does not match directory")
	}
	databasePath := filepath.Join(path, "session.db")
	if err := seedFromTemplate(databasePath); err != nil {
		return nil, err
	}
	db, err := openDatabase(databasePath)
	if err != nil {
		return nil, err
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := scanTail(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	var storedSessionID, storedProjectID string
	if err := db.QueryRowContext(ctx, `SELECT session_id,project_id FROM session_store_metadata WHERE singleton=1`).Scan(&storedSessionID, &storedProjectID); err != nil {
		db.Close()
		return nil, fmt.Errorf("read session store metadata: %w", err)
	}
	if storedSessionID != sessionID || storedProjectID != projectID {
		db.Close()
		return nil, fmt.Errorf("session database identity does not match directory")
	}
	return &handle{projectID: projectID, path: path, db: db}, nil
}

func (m *Manager) FindByID(ctx context.Context, sessionID string) (*domain.Session, error) {
	db, err := m.OpenSession(ctx, sessionID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return findSession(ctx, db, sessionID)
}

// ContextUsage returns the latest context-occupancy projection reported for a
// Session (the newest durable context_usage run event), or nil before the
// first report. It reads the projection from the Session's own database, so it
// is the same authority the live run stream replays.
func (m *Manager) ContextUsage(ctx context.Context, sessionID string) (*domain.SessionContextUsage, error) {
	db, err := m.OpenSession(ctx, sessionID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return readContextUsage(ctx, db, sessionID)
}

// readContextUsage returns the newest durable context_usage run event for a
// Session, or nil before the first report.
func readContextUsage(ctx context.Context, db *sql.DB, sessionID string) (*domain.SessionContextUsage, error) {
	var payloadJSON string
	err := db.QueryRowContext(ctx, `
		SELECT re.payload_json
		FROM run_events re
		JOIN agent_runs ar ON ar.id = re.run_id
		WHERE ar.session_id = ? AND re.event_type = 'context_usage'
		ORDER BY re.created_at DESC, re.event_id DESC
		LIMIT 1`, sessionID).Scan(&payloadJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var usage domain.SessionContextUsage
	if err := json.Unmarshal([]byte(payloadJSON), &usage); err != nil {
		return nil, fmt.Errorf("decode session context usage: %w", err)
	}
	return &usage, nil
}

func (m *Manager) ListByProject(ctx context.Context, projectID string, status string) ([]domain.Session, error) {
	cacheKey := projectID + "\x00" + status
	m.mu.Lock()
	if cached, ok := m.listCache[cacheKey]; ok {
		m.mu.Unlock()
		// Copy with an explicit capacity so an empty cached list stays a
		// non-nil slice: appending zero elements to a nil slice yields nil,
		// which would JSON-encode as null instead of [] and crash strict
		// consumers on the other end of the wire.
		sessions := make([]domain.Session, len(cached))
		copy(sessions, cached)
		return sessions, nil
	}
	m.mu.Unlock()

	sessionsDir := filepath.Join(m.ProjectsRoot, projectID, "sessions")
	entries, err := os.ReadDir(sessionsDir)
	if errors.Is(err, os.ErrNotExist) {
		return []domain.Session{}, nil
	}
	if err != nil {
		return nil, err
	}
	sessions := make([]domain.Session, 0, len(entries))
	for _, entry := range entries {
		if _, err := uuid.Parse(entry.Name()); err != nil {
			continue
		}
		m.mu.Lock()
		m.index[entry.Name()] = projectID
		m.mu.Unlock()
		session, err := m.FindByID(ctx, entry.Name())
		if err != nil {
			return nil, err
		}
		if session != nil && (status == "" || session.Status == status) {
			sessions = append(sessions, *session)
		}
	}
	sort.Slice(sessions, func(i, j int) bool {
		if !sessions[i].UpdatedAt.Equal(sessions[j].UpdatedAt) {
			return sessions[i].UpdatedAt.After(sessions[j].UpdatedAt)
		}
		return sessions[i].ID < sessions[j].ID
	})
	m.mu.Lock()
	// Store a copy that stays non-nil for empty lists (see the cache-hit
	// comment above): the stored value must marshal as [] on the wire.
	stored := make([]domain.Session, len(sessions))
	copy(stored, sessions)
	m.listCache[cacheKey] = stored
	m.mu.Unlock()
	return sessions, nil
}

// InvalidateProject drops every cached session list for a project, forcing the
// next ListByProject to re-read the filesystem. Writers call this after a
// successful mutation.
func (m *Manager) InvalidateProject(projectID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix := projectID + "\x00"
	for key := range m.listCache {
		if strings.HasPrefix(key, prefix) {
			delete(m.listCache, key)
		}
	}
}

// InvalidateSession drops the cached lists for the project that owns a session.
func (m *Manager) InvalidateSession(sessionID string) {
	m.mu.Lock()
	projectID := m.index[sessionID]
	m.mu.Unlock()
	if projectID != "" {
		m.InvalidateProject(projectID)
	}
}

func (m *Manager) RegisterOwner(kind, resourceID, sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.owners[kind+"\x00"+resourceID] = sessionID
}

func (m *Manager) OpenByResource(ctx context.Context, kind, resourceID string) (*sql.DB, string, error) {
	sessionID, err := m.SessionIDForResource(ctx, kind, resourceID)
	if err != nil {
		return nil, "", err
	}
	db, err := m.OpenSession(ctx, sessionID)
	return db, sessionID, err
}

func (m *Manager) SessionIDForResource(ctx context.Context, kind, resourceID string) (string, error) {
	source, ok := resourceSources[kind]
	if !ok {
		return "", fmt.Errorf("unsupported Session resource kind %q", kind)
	}
	key := kind + "\x00" + resourceID
	m.mu.Lock()
	if sessionID := m.owners[key]; sessionID != "" {
		m.mu.Unlock()
		return sessionID, nil
	}
	m.mu.Unlock()
	sessionIDs, err := m.AllSessionIDs()
	if err != nil {
		return "", err
	}
	for _, sessionID := range sessionIDs {
		db, err := m.OpenSession(ctx, sessionID)
		if err != nil {
			return "", err
		}
		var exists int
		query := "SELECT COUNT(*) FROM " + source.table + " WHERE " + source.column + "=?"
		if err := db.QueryRowContext(ctx, query, resourceID).Scan(&exists); err != nil {
			return "", err
		}
		if exists == 1 {
			m.RegisterOwner(kind, resourceID, sessionID)
			return sessionID, nil
		}
	}
	return "", sql.ErrNoRows
}

func (m *Manager) AllSessionIDs() ([]string, error) {
	projects, err := os.ReadDir(m.ProjectsRoot)
	if errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0)
	for _, project := range projects {
		if _, err := uuid.Parse(project.Name()); err != nil {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(m.ProjectsRoot, project.Name(), "sessions"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if _, err := uuid.Parse(entry.Name()); err != nil {
				continue
			}
			m.mu.Lock()
			m.index[entry.Name()] = project.Name()
			m.mu.Unlock()
			ids = append(ids, entry.Name())
		}
	}
	sort.Strings(ids)
	return ids, nil
}

type resourceSource struct {
	table  string
	column string
}

var resourceSources = map[string]resourceSource{
	"run":                 {"agent_runs", "id"},
	"message":             {"messages", "id"},
	"compaction":          {"context_compactions", "id"},
	"approval":            {"tool_approval_requests", "id"},
	"standing_approval":   {"standing_approvals", "id"},
	"delegation_group":    {"delegation_groups", "id"},
	"delegation_item":     {"delegation_items", "id"},
	"delegation_handle":   {"delegation_handles", "id"},
	"delegation_approval": {"delegation_approval_requests", "id"},
	"attention":           {"attention_items", "id"},
	"artifact":            {"artifacts", "id"},
	"flow_run":            {"run_agent_flow", "run_id"},
	"mcp_request":         {"mcp_requests", "id"},
}

func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var first error
	for sessionID, current := range m.handles {
		if err := current.db.Close(); err != nil && first == nil {
			first = err
		}
		delete(m.handles, sessionID)
	}
	return first
}

// applyHandlePolicy bounds how long a handle's connection may sit idle. The
// Session's pragmas travel in the DSN, so a connection database/sql closes and
// reopens later comes back with foreign keys, WAL, and the busy timeout already
// applied: nothing has to run again in between.
func (m *Manager) applyHandlePolicy(db *sql.DB) {
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(m.idleHandleTTL())
}

func (m *Manager) idleHandleTTL() time.Duration {
	if m.IdleHandleTTL > 0 {
		return m.IdleHandleTTL
	}
	return DefaultIdleHandleTTL
}

// OpenHandleCount reports how many Session databases this process keeps open.
func (m *Manager) OpenHandleCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.handles)
}

// ReleaseSession asks a Session's handle to give up its idle connection now.
// Archiving calls it: the Session will not be read again until it is restored,
// and its three descriptors should not wait for the idle timeout to lapse.
//
// Unlike closing the handle this is safe for anyone still holding the *sql.DB —
// the pool reopens a connection on demand — so a request that archives a Session
// and then reads it again keeps working, and only the idle descriptors go away.
func (m *Manager) ReleaseSession(sessionID string) {
	m.mu.Lock()
	current := m.handles[sessionID]
	m.mu.Unlock()
	if current == nil {
		return
	}
	current.db.SetMaxIdleConns(0)
}

// SweepHandles releases Session handles nothing can still be using and returns
// how many it closed. It runs opportunistically after an open (see maybeSweep);
// it is exported so a periodic caller can drive it instead.
//
// Eviction needs proof. A *sql.DB handed to a request cannot be recalled, and
// closing one under a live consumer turns that consumer's next query into
// "database is closed". Three conditions together are the proof this uses:
//
//   - OpenConnections() == 0. database/sql closes a connection once it has been
//     idle for IdleHandleTTL, so a zero count means nothing has queried this
//     Session in that window. A streaming Session polls every 250 ms and keeps
//     its connection: it is never a candidate.
//   - lastUsed is older than IdleHandleTTL. Redundant with the count while
//     IdleHandleTTL bounds the connection, and load-bearing if a caller disables
//     that bound.
//   - The Session holds no non-terminal Run. A Run parked on an approval queries
//     nothing for hours while its executor keeps the handle, so the Run table —
//     not the connection — is what says whether the work is over.
//
// A handle that fails any test is skipped, and a liveness query that fails counts
// as live: a sweep never guesses about work it cannot see. One pass examines at
// most maxSweepsPerPass handles, so the request that triggered the sweep pays a
// bounded price; the next sweep takes the rest.
func (m *Manager) SweepHandles() int {
	now := m.now()
	ttl := m.idleHandleTTL()
	type candidate struct {
		sessionID string
		handle    *handle
		// lastUsed is the value the decision was made on. An open refreshes it, so
		// comparing it at close time is how a stale decision is caught.
		lastUsed time.Time
	}
	candidates := make([]candidate, 0, 4)
	m.mu.Lock()
	m.lastSweep = now
	for sessionID, current := range m.handles {
		if current.db.Stats().OpenConnections != 0 || now.Sub(current.lastUsed) < ttl {
			continue
		}
		candidates = append(candidates, candidate{sessionID: sessionID, handle: current, lastUsed: current.lastUsed})
	}
	m.mu.Unlock()
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].handle.lastUsed.Before(candidates[j].handle.lastUsed)
	})
	closed, examined := 0, 0
	for _, entry := range candidates {
		if examined >= maxSweepsPerPass {
			break
		}
		examined++
		if sessionHasLiveRun(entry.handle.db) {
			continue
		}
		// Re-decide under the lock. A concurrent open either replaced the entry or
		// refreshed its lastUsed, and either way the handle it just handed out is
		// not the one this sweep examined: closing it would break that caller. The
		// connection count is deliberately not re-read here — the liveness query
		// above just opened one, and a cold handle proves itself cold by not having
		// one in the first place.
		m.mu.Lock()
		stillCurrent := m.handles[entry.sessionID] == entry.handle &&
			entry.handle.lastUsed.Equal(entry.lastUsed)
		if stillCurrent {
			delete(m.handles, entry.sessionID)
		}
		m.mu.Unlock()
		if !stillCurrent {
			continue
		}
		if err := entry.handle.db.Close(); err != nil {
			continue
		}
		closed++
	}
	return closed
}

// maybeSweep runs SweepHandles at most once per sweepInterval. Opens are the only
// thing that grows the handle table, so piggybacking the sweep on them keeps it
// bounded without a background goroutine the Manager would also have to own,
// stop, and reason about during shutdown.
func (m *Manager) maybeSweep() {
	m.mu.Lock()
	due := m.now().Sub(m.lastSweep) >= sweepInterval
	m.mu.Unlock()
	if due {
		m.SweepHandles()
	}
}

// sessionHasLiveRun reports whether the Session still holds a Run that can do
// work. A liveness query that cannot be answered counts as live.
func sessionHasLiveRun(db *sql.DB) bool {
	var live int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM agent_runs WHERE status IN ` + domain.RunStatusListSQL(domain.NonTerminalRunStatuses),
	).Scan(&live); err != nil {
		return true
	}
	return live > 0
}

// locate runs its directory scan unlocked; the index is read and written under
// short critical sections. Session and project IDs are UUIDs, so the joined
// paths cannot escape ProjectsRoot.
func (m *Manager) locate(sessionID string) (string, string, error) {
	m.mu.Lock()
	projectID := m.index[sessionID]
	m.mu.Unlock()
	if projectID != "" {
		return projectID, filepath.Join(m.ProjectsRoot, projectID, "sessions", sessionID), nil
	}
	projects, err := os.ReadDir(m.ProjectsRoot)
	if err != nil {
		return "", "", err
	}
	for _, project := range projects {
		if _, err := uuid.Parse(project.Name()); err != nil {
			continue
		}
		path := filepath.Join(m.ProjectsRoot, project.Name(), "sessions", sessionID)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", "", err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", "", fmt.Errorf("session must be a regular directory")
		}
		m.mu.Lock()
		m.index[sessionID] = project.Name()
		m.mu.Unlock()
		return project.Name(), path, nil
	}
	return "", "", os.ErrNotExist
}

func openDatabase(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_busy_timeout=5000")
	if err != nil {
		return nil, fmt.Errorf("open session database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping session database: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, fmt.Errorf("protect session database: %w", err)
	}
	return db, nil
}

func migrate(db *sql.DB) error {
	return sessionmigrations.Apply(db)
}

// backfillMessageSeq is kept as the package-local name for the existing tests;
// the implementation lives with the single migration applier.
func backfillMessageSeq(db *sql.DB) error {
	return sessionmigrations.BackfillMessageSeq(db)
}

func findSession(ctx context.Context, db *sql.DB, id string) (*domain.Session, error) {
	var session domain.Session
	var createdAt, updatedAt string
	err := db.QueryRowContext(ctx, `SELECT id,project_id,title,status,mode,active_leaf_message_id,active_branch_id,
		default_agent_profile_id,default_model_profile_id,compaction_policy_profile_id,
		source_session_id,source_message_id,created_at,updated_at FROM sessions WHERE id=?`, id).Scan(
		&session.ID, &session.ProjectID, &session.Title, &session.Status, &session.Mode,
		&session.ActiveLeafMessageID, &session.ActiveBranchID, &session.DefaultAgentProfileID,
		&session.DefaultModelProfileID, &session.CompactionPolicyProfileID,
		&session.SourceSessionID, &session.SourceMessageID, &createdAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	session.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return nil, err
	}
	session.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return nil, err
	}
	return &session, nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now().UTC()
	}
	return time.Now().UTC()
}
