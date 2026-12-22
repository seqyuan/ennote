package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setupGraphRunsServer wires a session-scoped Graph Runs server over an
// isolated Home (file project store + session store).
func setupGraphRunsServer(t *testing.T) (*Server, http.Handler, *domain.Project, *domain.Session, *sql.DB) {
	t.Helper()
	home := t.TempDir()
	projects := &projectstore.Store{Root: filepath.Join(home, "projects")}
	project, _, err := projects.CreateWithWorkspace(context.Background(),
		domain.CreateProjectInput{Name: "Project", HostPath: t.TempDir()})
	require.NoError(t, err)
	sessions := sessionstore.NewManager(projects.Root, projects)
	t.Cleanup(func() { _ = sessions.Close() })
	session, err := sessions.Create(context.Background(), domain.CreateSessionInput{ProjectID: project.ID, Title: "Session"})
	require.NoError(t, err)
	db, err := sessions.OpenSession(context.Background(), session.ID)
	require.NoError(t, err)
	server := &Server{Token: "test-token", SessionStores: sessions}
	return server, server.Handler(), project, session, db
}

func TestSessionGraphRunsLifecycle(t *testing.T) {
	_, handler, project, session, sessionDB := setupGraphRunsServer(t)
	ctx := context.Background()

	definitionJSON, _ := json.Marshal(&domain.FlowDefinition{
		SchemaVersion: 1, ID: "pipeline", Budget: domain.FlowBudget{MaxTotalTokens: 1000},
		Tasks: map[string]domain.FlowTask{"produce": {Type: domain.FlowTaskHero, Hero: "r@1", Goal: "run"}},
	})
	repo := &store.AgentFlowRunRepo{DB: sessionDB}
	run, err := repo.CreateFlowRun(ctx, store.CreateFlowRunInput{
		SessionID: session.ID, ProjectID: project.ID, FlowVersionID: "pipeline@v000001",
		DefinitionJSON: definitionJSON, ConfigDigest: "sha256:" + "a",
		InputsJSON: json.RawMessage(`{"inputs":{},"vars":{}}`),
	}, []store.FlowNodeFreeze{{
		TaskIndex: 0, Handle: "produce", HeroVersionID: "r@v000001",
		GoalDigest: "g", GoalText: "run", BudgetJSON: json.RawMessage(`{}`),
	}})
	require.NoError(t, err)

	// List returns the run, newest first.
	rec := request(t, handler, http.MethodGet, "/v1/sessions/"+session.ID+"/graph-runs", nil, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var listed []domain.RunAgentFlow
	decodeData(t, rec, &listed)
	require.Len(t, listed, 1)
	assert.Equal(t, run.RunID, listed[0].RunID)
	assert.Equal(t, domain.FlowStatePending, listed[0].State)

	// Detail returns run + nodes + frozen flow version.
	rec = request(t, handler, http.MethodGet, "/v1/sessions/"+session.ID+"/graph-runs/"+run.RunID, nil, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var detail graphRunDetail
	decodeData(t, rec, &detail)
	require.NotNil(t, detail.Run)
	require.Len(t, detail.Nodes, 1)
	assert.Equal(t, "produce", detail.Nodes[0].Handle)
	assert.Equal(t, 1, detail.FlowVersion)

	// Cross-session access is fail-closed.
	rec = request(t, handler, http.MethodGet, "/v1/sessions/other-session/graph-runs/"+run.RunID, nil, true)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())

	// Cancel requests cancellation (pending run still returns 200).
	rec = request(t, handler, http.MethodPost, "/v1/sessions/"+session.ID+"/graph-runs/"+run.RunID+"/cancel", nil, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var cancelRequested int
	require.NoError(t, sessionDB.QueryRow(`SELECT cancel_requested FROM run_agent_flow WHERE run_id=?`, run.RunID).Scan(&cancelRequested))
	assert.Equal(t, 1, cancelRequested)

	// Resume a failed run resets it to pending.
	_, err = repo.UpdateFlowState(ctx, run.RunID, domain.FlowStateFailed, 0, "boom")
	require.NoError(t, err)
	rec = request(t, handler, http.MethodPost, "/v1/sessions/"+session.ID+"/graph-runs/"+run.RunID+"/resume", nil, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resumed domain.RunAgentFlow
	decodeData(t, rec, &resumed)
	assert.Equal(t, domain.FlowStatePending, resumed.State)

	// A running run is not resumable.
	_, err = repo.UpdateFlowState(ctx, run.RunID, domain.FlowStateRunning, 0, "")
	require.NoError(t, err)
	rec = request(t, handler, http.MethodPost, "/v1/sessions/"+session.ID+"/graph-runs/"+run.RunID+"/resume", nil, true)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
}

// seedGraphRun freezes one Graph Run whose "produce" task declares an acceptance
// clause (or none at all) so the handlers can be read back for the run-level
// summary.
func seedGraphRun(t *testing.T, repo *store.AgentFlowRunRepo, projectID, sessionID string,
	acceptance json.RawMessage) string {
	t.Helper()
	definitionJSON, err := json.Marshal(&domain.FlowDefinition{
		SchemaVersion: 1, ID: "pipeline", Budget: domain.FlowBudget{MaxTotalTokens: 1000},
		Tasks: map[string]domain.FlowTask{
			"produce": {Type: domain.FlowTaskHero, Hero: "r@1", Goal: "run"},
			"review":  {Type: domain.FlowTaskHero, Hero: "r@1", Goal: "review", Depends: []string{"produce"}},
		},
	})
	require.NoError(t, err)
	run, err := repo.CreateFlowRun(context.Background(), store.CreateFlowRunInput{
		SessionID: sessionID, ProjectID: projectID, FlowVersionID: "pipeline@v000001",
		DefinitionJSON: definitionJSON, ConfigDigest: "sha256:" + "a",
		InputsJSON: json.RawMessage(`{"inputs":{},"vars":{}}`),
	}, []store.FlowNodeFreeze{
		{TaskIndex: 0, Handle: "produce", GoalDigest: "g", GoalText: "run",
			BudgetJSON: json.RawMessage(`{}`), AcceptanceJSON: acceptance},
		{TaskIndex: 1, Handle: "review", GoalDigest: "g", GoalText: "review",
			BudgetJSON: json.RawMessage(`{}`), AcceptanceJSON: json.RawMessage(`[]`)},
	})
	require.NoError(t, err)
	return run.RunID
}

// The detail payload carries the run-level summary the UI needs to mark a
// completed-but-unverified run, and it rides on `run` so the response object
// stays closed.
func TestSessionGraphRunsCarryAcceptanceSummary(t *testing.T) {
	_, handler, project, session, sessionDB := setupGraphRunsServer(t)
	repo := &store.AgentFlowRunRepo{DB: sessionDB}
	runID := seedGraphRun(t, repo, project.ID, session.ID,
		json.RawMessage(`[{"check":"non-empty","file":"outputs/qc.csv"}]`))

	verdict := json.RawMessage(`{"result":"unverified","checks":[{"check":"non-empty","verdict":"unverified","code":"evidence_timeout"}]}`)
	_, err := repo.UpdateNode(context.Background(), runID, store.NodeUpdate{
		TaskIndex: 0, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeCompleted, AcceptanceVerdict: &verdict,
	})
	require.NoError(t, err)

	rec := request(t, handler, http.MethodGet,
		"/v1/sessions/"+session.ID+"/graph-runs/"+runID, nil, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var detail graphRunDetail
	decodeData(t, rec, &detail)
	require.NotNil(t, detail.Run.Acceptance)
	assert.Equal(t, domain.AcceptanceSummary{Total: 1, Unverified: 1}, *detail.Run.Acceptance)
	require.Len(t, detail.Nodes, 2)
	assert.JSONEq(t, string(verdict), string(detail.Nodes[0].AcceptanceVerdict))

	// The list is what the Run cards read, so it carries the same summary without
	// a second round trip for the nodes.
	rec = request(t, handler, http.MethodGet, "/v1/sessions/"+session.ID+"/graph-runs", nil, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var listed []domain.RunAgentFlow
	decodeData(t, rec, &listed)
	require.Len(t, listed, 1)
	require.NotNil(t, listed[0].Acceptance)
	assert.Equal(t, domain.AcceptanceSummary{Total: 1, Unverified: 1}, *listed[0].Acceptance)
}

// A run whose tasks declared nothing stays exactly as it was: no summary, not a
// zeroed one that would render as "all verified".
func TestSessionGraphRunWithoutAcceptanceOmitsSummary(t *testing.T) {
	_, handler, project, session, sessionDB := setupGraphRunsServer(t)
	repo := &store.AgentFlowRunRepo{DB: sessionDB}
	runID := seedGraphRun(t, repo, project.ID, session.ID, json.RawMessage(`[]`))

	rec := request(t, handler, http.MethodGet,
		"/v1/sessions/"+session.ID+"/graph-runs/"+runID, nil, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var detail graphRunDetail
	decodeData(t, rec, &detail)
	assert.Nil(t, detail.Run.Acceptance)

	rec = request(t, handler, http.MethodGet, "/v1/sessions/"+session.ID+"/graph-runs", nil, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var listed []domain.RunAgentFlow
	decodeData(t, rec, &listed)
	require.Len(t, listed, 1)
	assert.Nil(t, listed[0].Acceptance)
	assert.NotContains(t, rec.Body.String(), `"acceptance"`,
		"the field must be absent from the payload, not null")
}

// The fork handler is a thin seam over graphrun.Service.Fork: it guards the
// source run's existence and session ownership, requires fromTask, and maps the
// starter's coded errors to their HTTP status. The fork itself is stubbed so the
// test pins routing and the response shape, not the copy semantics (those live
// in the store/graphrun tests).
func TestSessionGraphRunFork(t *testing.T) {
	server, handler, project, session, sessionDB := setupGraphRunsServer(t)
	repo := &store.AgentFlowRunRepo{DB: sessionDB}
	runID := seedGraphRun(t, repo, project.ID, session.ID, json.RawMessage(`[]`))
	forkPath := "/v1/sessions/" + session.ID + "/graph-runs/" + runID + "/fork"
	body := map[string]any{"fromTask": "review"}

	// fromTask is required before the seam is reached.
	rec := request(t, handler, http.MethodPost, forkPath, map[string]any{}, true)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())

	// No runner wired -> 503.
	rec = request(t, handler, http.MethodPost, forkPath, body, true)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())

	// Success returns the new run with its lineage back to the source.
	server.GraphRunFork = func(_ context.Context, projectID, sessionID, sourceRunID, fromTask, toRevision, idempotencyKey string) (*domain.RunAgentFlow, error) {
		assert.Equal(t, project.ID, projectID)
		assert.Equal(t, session.ID, sessionID)
		assert.Equal(t, runID, sourceRunID)
		assert.Equal(t, "review", fromTask)
		assert.Equal(t, "", idempotencyKey)
		return &domain.RunAgentFlow{
			RunID: "forked-run", SessionID: sessionID, ProjectID: projectID,
			State: domain.FlowStatePending, ForkedFromRunID: sourceRunID,
			ForkedFromTask: fromTask, ForkReplayed: true,
		}, nil
	}
	rec = request(t, handler, http.MethodPost, forkPath, body, true)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var forked domain.RunAgentFlow
	decodeData(t, rec, &forked)
	assert.Equal(t, "forked-run", forked.RunID)
	assert.Equal(t, runID, forked.ForkedFromRunID)
	assert.Equal(t, "review", forked.ForkedFromTask)
	assert.True(t, forked.ForkReplayed)

	// The starter's coded errors keep their own status; an uncoded failure is a
	// 409 graph_run_fork_failed rather than a flattened 422.
	for _, tc := range []struct {
		err    error
		status int
	}{
		{domain.NewCodedError(domain.ErrorForkRunNotTerminal, errors.New("running")), http.StatusConflict},
		{domain.NewCodedError(domain.ErrorForkRevisionUnreadable, errors.New("no revision")), http.StatusConflict},
		{domain.NewCodedError(domain.ErrorForkTaskUnknown, errors.New("unknown")), http.StatusUnprocessableEntity},
		{domain.NewCodedError(domain.ErrorForkIdempotencyConflict, errors.New("key reused")), http.StatusConflict},
		{errors.New("boom"), http.StatusConflict},
	} {
		server.GraphRunFork = func(context.Context, string, string, string, string, string, string) (*domain.RunAgentFlow, error) {
			return nil, tc.err
		}
		rec = request(t, handler, http.MethodPost, forkPath, body, true)
		require.Equal(t, tc.status, rec.Code, rec.Body.String())
	}

	// Cross-session access is fail-closed before the seam.
	rec = request(t, handler, http.MethodPost,
		"/v1/sessions/other-session/graph-runs/"+runID+"/fork", body, true)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
}

// The Idempotency-Key header is trimmed and passed through to the fork seam;
// an invalid key is rejected before the seam is reached.
func TestSessionGraphRunForkIdempotencyKeyHeader(t *testing.T) {
	server, handler, project, session, sessionDB := setupGraphRunsServer(t)
	repo := &store.AgentFlowRunRepo{DB: sessionDB}
	runID := seedGraphRun(t, repo, project.ID, session.ID, json.RawMessage(`[]`))
	forkPath := "/v1/sessions/" + session.ID + "/graph-runs/" + runID + "/fork"
	body := map[string]any{"fromTask": "review"}

	var gotKey string
	server.GraphRunFork = func(_ context.Context, _, _, _, fromTask, toRevision, idempotencyKey string) (*domain.RunAgentFlow, error) {
		gotKey = idempotencyKey
		return &domain.RunAgentFlow{
			RunID: "forked-run", SessionID: session.ID, ProjectID: project.ID,
			State: domain.FlowStatePending, ForkedFromRunID: runID,
			ForkedFromTask: fromTask, ForkReplayed: true,
		}, nil
	}

	post := func(key string) *httptest.ResponseRecorder {
		encoded, err := json.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, forkPath, bytes.NewReader(encoded))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	rec := post("  retry-key  ")
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.Equal(t, "retry-key", gotKey)

	for _, key := range []string{"   ", strings.Repeat("k", 129), "bad\x01key", "del\x7f"} {
		rec := post(key)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "fork_idempotency_key_invalid")
	}
	assert.Equal(t, "retry-key", gotKey, "invalid keys must never reach the seam")
}

// The detail of a forked run projects the copied ancestors' spend from the source
// run's child budget ledger (the fork clears its own child ids and counts only its
// own spend). An unreadable source is "unavailable", never a misleading zero; a
// non-forked run carries no projection at all.
func TestSessionGraphRunInheritedUsage(t *testing.T) {
	_, handler, project, session, sessionDB := setupGraphRunsServer(t)
	repo := &store.AgentFlowRunRepo{DB: sessionDB}
	ctx := context.Background()
	sourceID := seedGraphRun(t, repo, project.ID, session.ID, json.RawMessage(`[]`))

	nodes, err := repo.ListNodes(ctx, sourceID)
	require.NoError(t, err)
	produceIndex := 0
	for _, node := range nodes {
		if node.Handle == "produce" {
			produceIndex = node.TaskIndex
		}
	}
	_, err = repo.UpdateNode(ctx, sourceID, store.NodeUpdate{
		TaskIndex: produceIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodePending},
		SetState: domain.FlowNodeCompleted, ChildRunID: "child-produce",
	})
	require.NoError(t, err)
	const budgetTime = "2026-11-15T00:00:00Z"
	_, err = sessionDB.Exec(`INSERT INTO agent_runs (id,session_id,run_kind,parent_run_id,created_at)
		VALUES (?,?,?,?,?)`, "child-produce", session.ID, "delegated_agent", "child-produce", budgetTime)
	require.NoError(t, err)
	_, err = sessionDB.Exec(`INSERT INTO run_budgets (run_id,reserved_at,consumed_tokens) VALUES (?,?,?)`,
		"child-produce", budgetTime, 1200)
	require.NoError(t, err)
	require.NoError(t, repo.TerminateAnchor(ctx, sourceID, domain.RunSucceeded, "", ""))
	_, err = repo.UpdateFlowState(ctx, sourceID, domain.FlowStateCompleted, 0, "")
	require.NoError(t, err)

	snap, err := repo.GetRunSnapshot(ctx, sourceID)
	require.NoError(t, err)
	forked, _, err := repo.ForkFlowRun(ctx, store.CreateFlowRunInput{
		SessionID: snap.Run.SessionID, ProjectID: snap.Run.ProjectID, FlowVersionID: snap.Run.FlowVersionID,
		DefinitionJSON: snap.DefinitionJSON, ConfigDigest: snap.ConfigDigest, InputsJSON: snap.Run.InputsJSON,
	}, sourceID, "review", map[string]bool{"produce": true}, "")
	require.NoError(t, err)

	rec := request(t, handler, http.MethodGet,
		"/v1/sessions/"+session.ID+"/graph-runs/"+forked.RunID, nil, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var detail graphRunDetail
	decodeData(t, rec, &detail)
	require.NotNil(t, detail.InheritedUsage)
	assert.True(t, detail.InheritedUsage.Available)
	assert.Equal(t, int64(1200), detail.InheritedUsage.TotalTokens)
	assert.Equal(t, map[string]int64{"produce": 1200}, detail.InheritedUsage.ByHandle)
	assert.Equal(t, int64(0), detail.Run.TotalTokensUsed, "inherited spend is not the fork's own")

	// A non-forked run carries no projection.
	rec = request(t, handler, http.MethodGet,
		"/v1/sessions/"+session.ID+"/graph-runs/"+sourceID, nil, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var sourceDetail graphRunDetail
	decodeData(t, rec, &sourceDetail)
	assert.Nil(t, sourceDetail.InheritedUsage)

	// An unreadable source is "unavailable", not zero.
	_, err = sessionDB.Exec(`UPDATE run_agent_flow SET forked_from_run_id=? WHERE run_id=?`,
		"missing-source", forked.RunID)
	require.NoError(t, err)
	rec = request(t, handler, http.MethodGet,
		"/v1/sessions/"+session.ID+"/graph-runs/"+forked.RunID, nil, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var unavailable graphRunDetail
	decodeData(t, rec, &unavailable)
	require.NotNil(t, unavailable.InheritedUsage)
	assert.False(t, unavailable.InheritedUsage.Available)
	assert.Equal(t, int64(0), unavailable.InheritedUsage.TotalTokens)
	assert.Empty(t, unavailable.InheritedUsage.ByHandle)
}
