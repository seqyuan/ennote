package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// coordinationFixture builds a minimal Server with a real Session database and an
// authoritative coordination ledger. The coordination endpoints read only
// Coordination and SessionStores, so no other repo needs wiring.
func coordinationFixture(t *testing.T) (*Server, *sql.DB, string, string, *store.CoordinationRepo) {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	projects := &projectstore.Store{Root: filepath.Join(home, "projects")}
	project, _, err := projects.CreateWithWorkspace(ctx, domain.CreateProjectInput{Name: "Coord", HostPath: t.TempDir()})
	require.NoError(t, err)
	sessions := sessionstore.NewManager(projects.Root, projects)
	t.Cleanup(func() { require.NoError(t, sessions.Close()) })
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: project.ID, Title: "Coord"})
	require.NoError(t, err)
	db, err := sessions.OpenSession(ctx, session.ID)
	require.NoError(t, err)
	coordDB, err := store.OpenCoordination(filepath.Join(home, "data", "coordination.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, coordDB.Close()) })
	server := &Server{
		DB: db, Token: "test-token", Sandbox: "none", SessionStores: sessions,
		Coordination: coordDB, Projects: &store.ProjectRepo{Files: projects},
	}
	return server, db, session.ID, project.ID, store.NewCoordinationRepo(coordDB)
}

type flowNodeSpec struct {
	acceptance string
	verdict    string
	errorCode  string
}

func seedFlowRun(t *testing.T, db *sql.DB, sessionID, projectID, runID, state string, nodes []flowNodeSpec) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := db.Exec(`INSERT INTO run_agent_flow
		(run_id,session_id,project_id,flow_version_id,manifest_digest,inputs_json,state,total_tokens_used,created_at,updated_at,definition_json,config_digest)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		runID, sessionID, projectID, "flow@v000001", "manifest", "{}", state, 0, now, now, "{}",
		"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	require.NoError(t, err)
	for i, n := range nodes {
		_, err := db.Exec(`INSERT INTO run_agent_flow_nodes
			(run_id,task_index,handle,terminal_state,created_at,acceptance_json,acceptance_verdict,error_code)
			VALUES (?,?,?,?,?,?,?,?)`,
			runID, i, "task", "completed", now, n.acceptance, n.verdict, n.errorCode)
		require.NoError(t, err)
	}
}

// seedLedger creates an accepted Commitment with one Assignment against target.
func seedLedger(t *testing.T, repo *store.CoordinationRepo, sessionID, projectID, kind, targetID string) domain.Commitment {
	t.Helper()
	ctx := context.Background()
	c := domain.Commitment{
		ID: newID(), ProjectID: projectID, SessionID: sessionID, Title: "ledger",
		Acceptance: "holds", State: domain.CommitmentAccepted, CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.CreateCommitment(ctx, c))
	a := domain.Assignment{
		ID: newID(), CommitmentID: c.ID, ProjectID: projectID, SessionID: sessionID,
		Goal: "goal", Acceptance: "holds", Target: domain.TargetRef{Kind: kind, ID: targetID},
		Placement: "local", CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.CreateAssignment(ctx, a))
	return c
}

func fetchBoard(t *testing.T, server *Server, projectID string) boardPage {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/v1/board?projectId="+projectID, nil)
	request.Header.Set("Authorization", "Bearer test-token")
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var envelope struct {
		Data boardPage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &envelope))
	return envelope.Data
}

func onlyCard(t *testing.T, page boardPage) boardCard {
	t.Helper()
	require.Len(t, page.Items, 1)
	return page.Items[0]
}

// C3: a does_not_hold verdict derives run_failed and the read path never rewrites
// the persisted verdict.
func TestDeriveRunFailedFromRealGraph(t *testing.T) {
	server, db, sessionID, projectID, repo := coordinationFixture(t)
	seedFlowRun(t, db, sessionID, projectID, "flow-failed", "failed", []flowNodeSpec{
		{acceptance: "[{}]", verdict: `{"result":"does_not_hold"}`, errorCode: "acceptance_failed"},
	})
	seedLedger(t, repo, sessionID, projectID, "flow", "flow-failed")

	card := onlyCard(t, fetchBoard(t, server, projectID))
	assert.Equal(t, domain.DeriveBlockerRunFailed, card.Blocker)
	assert.Equal(t, domain.BoardNeedsMe, card.BoardBucket)
	assert.Equal(t, domain.AttentionDelegationFailed, card.AttentionKind)
	assert.True(t, card.ClosingRequiresHuman)

	var verdict string
	require.NoError(t, db.QueryRow(`SELECT acceptance_verdict FROM run_agent_flow_nodes WHERE run_id=?`, "flow-failed").Scan(&verdict))
	assert.Equal(t, `{"result":"does_not_hold"}`, verdict)
}

// C4: unverified and all-holds derive their own buckets; closing always needs a human.
func TestDeriveUnverified(t *testing.T) {
	server, db, sessionID, projectID, repo := coordinationFixture(t)
	seedFlowRun(t, db, sessionID, projectID, "flow-unverified", "completed", []flowNodeSpec{
		{acceptance: "[{}]", verdict: `{"result":"unverified"}`},
	})
	seedLedger(t, repo, sessionID, projectID, "flow", "flow-unverified")
	card := onlyCard(t, fetchBoard(t, server, projectID))
	assert.Equal(t, domain.DeriveBlockerUnverified, card.Blocker)
	assert.Equal(t, domain.BoardNeedsMe, card.BoardBucket)
	assert.Equal(t, domain.AttentionNeedsInput, card.AttentionKind)
	assert.True(t, card.ClosingRequiresHuman)
}

func TestDeriveMet(t *testing.T) {
	server, db, sessionID, projectID, repo := coordinationFixture(t)
	seedFlowRun(t, db, sessionID, projectID, "flow-met", "completed", []flowNodeSpec{
		{acceptance: "[{}]", verdict: `{"result":"holds"}`},
		{acceptance: "[{}]", verdict: `{"result":"holds"}`},
	})
	seedLedger(t, repo, sessionID, projectID, "flow", "flow-met")
	card := onlyCard(t, fetchBoard(t, server, projectID))
	assert.Equal(t, domain.DeriveBlockerMet, card.Blocker)
	assert.Equal(t, domain.BoardDone, card.BoardBucket)
	assert.Equal(t, domain.AttentionDelegationCompleted, card.AttentionKind)
	assert.True(t, card.ClosingRequiresHuman)
}

// C5: the three child blockers map to their buckets without any acceptance declaration.
func TestDeriveChildBlockers(t *testing.T) {
	cases := []struct {
		code    string
		blocker string
		bucket  domain.BoardBucket
		kind    domain.AttentionKind
	}{
		{"blocked:missing_evidence", "missing_evidence", domain.BoardNeedsMe, domain.AttentionNeedsInput},
		{"blocked:needs_user_input", "needs_user_input", domain.BoardNeedsMe, domain.AttentionNeedsInput},
		{"blocked:external_wait", "external_wait", domain.BoardScheduled, ""},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			server, db, sessionID, projectID, repo := coordinationFixture(t)
			seedFlowRun(t, db, sessionID, projectID, "flow-blocked", "completed", []flowNodeSpec{
				{errorCode: tc.code},
			})
			seedLedger(t, repo, sessionID, projectID, "flow", "flow-blocked")
			card := onlyCard(t, fetchBoard(t, server, projectID))
			assert.Equal(t, tc.blocker, card.Blocker)
			assert.Equal(t, tc.bucket, card.BoardBucket)
			assert.Equal(t, tc.kind, card.AttentionKind)
		})
	}
}

// C6: the board read path issues only SELECTs against the Session database. With
// query_only ON any write would fail readonly and surface as a 500.
func TestBoardReadPathIssuesOnlySelects(t *testing.T) {
	server, db, sessionID, projectID, repo := coordinationFixture(t)
	seedFlowRun(t, db, sessionID, projectID, "flow-readonly", "completed", []flowNodeSpec{
		{acceptance: "[{}]", verdict: `{"result":"holds"}`},
	})
	seedLedger(t, repo, sessionID, projectID, "flow", "flow-readonly")
	// The Session is already open and cached, so the board's OpenSession is a cache
	// hit and never runs the tail-scan DELETE.
	_, err := db.Exec(`PRAGMA query_only=ON`)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`PRAGMA query_only=OFF`) })

	card := onlyCard(t, fetchBoard(t, server, projectID))
	assert.Equal(t, domain.BoardDone, card.BoardBucket)
}

// C7: the board is recomputable from the same persisted facts after the ledger
// handle is rebuilt — nothing is cached in the derivation.
func TestBoardDerivationIsRecomputable(t *testing.T) {
	server, db, sessionID, projectID, repo := coordinationFixture(t)
	seedFlowRun(t, db, sessionID, projectID, "flow-recompute", "failed", []flowNodeSpec{
		{acceptance: "[{}]", verdict: `{"result":"does_not_hold"}`},
	})
	seedLedger(t, repo, sessionID, projectID, "flow", "flow-recompute")
	first := onlyCard(t, fetchBoard(t, server, projectID))

	reopened, err := store.OpenCoordination(coordinationPath(t, server))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reopened.Close()) })
	server.Coordination = reopened
	second := onlyCard(t, fetchBoard(t, server, projectID))

	assert.Equal(t, first.Blocker, second.Blocker)
	assert.Equal(t, first.BoardBucket, second.BoardBucket)
	assert.Equal(t, first.AttentionKind, second.AttentionKind)
	assert.Equal(t, domain.DeriveBlockerRunFailed, second.Blocker)
}

// C8: the target reference survives a Worker restart (a fresh Session manager over
// the same files); the ledger points at durable ids, not in-memory state.
func TestLedgerTargetSurvivesLifecycle(t *testing.T) {
	server, db, sessionID, projectID, repo := coordinationFixture(t)
	seedFlowRun(t, db, sessionID, projectID, "flow-lifecycle", "completed", []flowNodeSpec{
		{acceptance: "[{}]", verdict: `{"result":"holds"}`},
	})
	seedLedger(t, repo, sessionID, projectID, "flow", "flow-lifecycle")
	before := onlyCard(t, fetchBoard(t, server, projectID))

	restarted := sessionstore.NewManager(server.Projects.Files.Root, server.Projects.Files)
	t.Cleanup(func() { require.NoError(t, restarted.Close()) })
	server.SessionStores = restarted
	after := onlyCard(t, fetchBoard(t, server, projectID))

	assert.Equal(t, before.BoardBucket, after.BoardBucket)
	assert.Equal(t, domain.BoardDone, after.BoardBucket)
	assert.Equal(t, before.Commitment.ID, after.Commitment.ID)
}

// coordinationPath recovers the ledger file path from the open handle so a test can
// reopen it as a fresh handle.
func coordinationPath(t *testing.T, server *Server) string {
	t.Helper()
	var seq int
	var name, file string
	require.NoError(t, server.Coordination.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file))
	require.Equal(t, "main", name)
	require.NotEmpty(t, file)
	return file
}

// TestCoordinationEndpointsRequireAuth pins that every coordination route sits
// behind the global worker auth middleware: an unauthenticated request is rejected
// with 401 before any handler runs, and no ledger state is written. Auth is
// centralized in Server.middleware rather than per-handler, so this guards the
// whole surface against a future route registered outside the authenticated mux.
func TestCoordinationEndpointsRequireAuth(t *testing.T) {
	server, _, sessionID, projectID, repo := coordinationFixture(t)
	handler := server.Handler()
	body := map[string]any{"projectId": projectID, "sessionId": sessionID, "title": "x", "acceptance": "y"}
	for _, call := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/v1/commitments", body},
		{http.MethodPost, "/v1/commitments/c1/accept", nil},
		{http.MethodPost, "/v1/commitments/c1/drop", nil},
		{http.MethodPost, "/v1/commitments/c1/close", map[string]any{"evidence": map[string]any{}}},
		{http.MethodPost, "/v1/commitments/c1/assignments", map[string]any{"sessionId": sessionID, "goal": "g", "target": map[string]any{"kind": "run", "id": "r1"}}},
		{http.MethodPost, "/v1/leases", map[string]any{"assignmentId": "a1"}},
		{http.MethodGet, "/v1/board?projectId=" + projectID, nil},
	} {
		response := request(t, handler, call.method, call.path, call.body, false)
		assert.Equal(t, http.StatusUnauthorized, response.Code, call.method+" "+call.path)
	}
	commitments, err := repo.ListCommitments(context.Background(), projectID)
	require.NoError(t, err)
	assert.Empty(t, commitments, "unauthenticated requests must write no ledger state")
}
