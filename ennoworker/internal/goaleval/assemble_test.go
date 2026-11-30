package goaleval

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/llm"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sessionFixture builds a real Project + Session database and an authoritative
// coordination ledger, then seeds a terminal flow Run with a does_not_hold verdict
// and an opt-in Commitment whose latest Assignment targets that flow. It mirrors
// the wiring main_v2 installs on the settle hook: a SessionAssembler reading the
// Session database and a ConfigRuntimeResolver reading the frozen effective config.
func sessionFixture(t *testing.T) (*Service, *store.CoordinationRepo, *sql.DB, *domain.AgentRun, string) {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	projects := &projectstore.Store{Root: filepath.Join(home, "projects")}
	project, _, err := projects.CreateWithWorkspace(ctx, domain.CreateProjectInput{Name: "Eval", HostPath: t.TempDir()})
	require.NoError(t, err)
	sessions := sessionstore.NewManager(projects.Root, projects)
	t.Cleanup(func() { require.NoError(t, sessions.Close()) })
	session, err := sessions.Create(ctx, domain.CreateSessionInput{ProjectID: project.ID, Title: "Eval"})
	require.NoError(t, err)
	db, err := sessions.OpenSession(ctx, session.ID)
	require.NoError(t, err)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = db.Exec(`INSERT INTO run_agent_flow
		(run_id,session_id,project_id,flow_version_id,manifest_digest,inputs_json,state,total_tokens_used,created_at,updated_at,definition_json,config_digest)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		"flow-1", session.ID, project.ID, "flow@v000001", "manifest", "{}", "failed", 0, now, now, "{}",
		"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO run_agent_flow_nodes
		(run_id,task_index,handle,terminal_state,created_at,acceptance_json,acceptance_verdict,error_code)
		VALUES (?,?,?,?,?,?,?,?)`,
		"flow-1", 0, "task", "completed", now, "[{}]", `{"result":"does_not_hold"}`, "acceptance_failed")
	require.NoError(t, err)

	coordDB, err := store.OpenCoordination(filepath.Join(home, "data", "coordination.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, coordDB.Close()) })
	repo := store.NewCoordinationRepo(coordDB)
	c := domain.Commitment{
		ID: "c1", ProjectID: project.ID, SessionID: session.ID, Title: "goal",
		Acceptance: "all tests green", AcceptanceDigest: "goal-digest-1",
		State: domain.CommitmentAccepted, AutoContinuation: true, CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.CreateCommitment(ctx, c))
	require.NoError(t, repo.CreateAssignment(ctx, domain.Assignment{
		ID: "a1", CommitmentID: "c1", ProjectID: project.ID, SessionID: session.ID,
		Goal: "g", Acceptance: "all tests green", Target: domain.TargetRef{Kind: "flow", ID: "flow-1"},
		Placement: "local", CreatedAt: time.Now().UTC(),
	}))

	effective, err := json.Marshal(domain.EffectiveRunConfig{
		InitialRuntime: domain.ModelRuntimeSnapshot{APIModel: "fast-model", ModelProfileID: "mp-1"},
	})
	require.NoError(t, err)
	run := &domain.AgentRun{SessionID: session.ID, EffectiveConfig: effective}

	s := &Service{
		Coordination: repo,
		Assembler:    &SessionAssembler{Sessions: sessions},
		Runtime:      ConfigRuntimeResolver{},
		Deadline:     time.Second,
		Now:          func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
	return s, repo, db, run, session.ID
}

// TestSettleTriggersEvalOnRealSession proves the settle path evaluates an opt-in
// Commitment from real assembled evidence: a does_not_hold verdict forces
// run_failed, and the judgment cites the real flow node handle.
func TestSettleTriggersEvalOnRealSession(t *testing.T) {
	s, repo, _, run, _ := sessionFixture(t)
	s.Providers = func(domain.ModelRuntimeSnapshot) (llm.Provider, error) {
		return &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
			return textCompletion(`{"kind":"blocked","blocker":"run_failed","evidence":[{"source":"verdict:task","ref":"does_not_hold"}]}`, 20), nil
		}}, nil
	}
	require.NoError(t, s.EvaluateSettled(context.Background(), run))
	eval := readLastEval(t, repo, "c1")
	assert.Equal(t, domain.GoalEvalOK, eval.Status)
	assert.Equal(t, domain.GoalEvalBlocked, eval.Kind)
	assert.Equal(t, domain.GoalBlockerRunFailed, eval.Blocker)
	assert.Equal(t, "mp-1", eval.ModelProfileID)
	assert.NotEmpty(t, eval.EvidenceDigest)
}

// TestEvalErrorDoesNotFailSettle proves the shadow slice is best-effort: a provider
// failure becomes a fail-closed last_eval and EvaluateSettled still returns nil, so
// the Run settle that triggered it is never broken.
func TestEvalErrorDoesNotFailSettle(t *testing.T) {
	s, repo, _, run, _ := sessionFixture(t)
	s.Providers = func(domain.ModelRuntimeSnapshot) (llm.Provider, error) {
		return &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
			return domain.Completion{}, assert.AnError
		}}, nil
	}
	require.NoError(t, s.EvaluateSettled(context.Background(), run), "eval failure must not fail the settle")
	eval := readLastEval(t, repo, "c1")
	assert.Equal(t, domain.GoalEvalProviderFailed, eval.Status)
	assert.Empty(t, eval.Kind)
}

// TestAssemblerWritesNoSessionFacts proves the evidence adapter and evaluator never
// write session.db execution facts: with the Session database set query_only, the
// whole settle evaluation still succeeds (its only write is the coordination ledger).
func TestAssemblerWritesNoSessionFacts(t *testing.T) {
	s, repo, db, run, _ := sessionFixture(t)
	_, err := db.Exec(`PRAGMA query_only = ON`)
	require.NoError(t, err)
	s.Providers = func(domain.ModelRuntimeSnapshot) (llm.Provider, error) {
		return &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
			return textCompletion(`{"kind":"blocked","blocker":"run_failed","evidence":[{"source":"verdict:task","ref":"does_not_hold"}]}`, 20), nil
		}}, nil
	}
	require.NoError(t, s.EvaluateSettled(context.Background(), run))
	assert.Equal(t, domain.GoalEvalOK, readLastEval(t, repo, "c1").Status)
}

// TestSessionAssemblerBoundsEvidence pins the bounded-input contract: the goal and
// session windows are capped at their rune budgets (never the full history), and
// raw tool_call parts are excluded from the model-facing window.
func TestSessionAssemblerBoundsEvidence(t *testing.T) {
	s, repo, db, run, sessionID := sessionFixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	long := strings.Repeat("a", 5000)
	_, err := db.Exec(`INSERT INTO messages (id, session_id, role, created_at, seq) VALUES (?, ?, 'user', ?, 1)`,
		"m-long", sessionID, now)
	require.NoError(t, err)
	textPayload, err := json.Marshal(domain.ContentBlock{Kind: domain.ContentText, Text: long})
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO message_parts (id, message_id, ordinal, block_kind, payload_json) VALUES (?, ?, 0, 'text', ?)`,
		"p-text", "m-long", string(textPayload))
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO message_parts (id, message_id, ordinal, block_kind, payload_json) VALUES (?, ?, 1, 'tool_call', ?)`,
		"p-tool", "m-long", `{"kind":"tool_call","text":"RAW_TOOL_CALL_SECRET"}`)
	require.NoError(t, err)

	c := domain.Commitment{
		ID: "c-bound", SessionID: sessionID, Title: "bound",
		Acceptance: long, AcceptanceDigest: "goal-bound", State: domain.CommitmentAccepted,
		AutoContinuation: true, CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.CreateCommitment(ctx, c))
	a := domain.Assignment{
		ID: "a-bound", CommitmentID: c.ID, SessionID: sessionID, Goal: "g", Acceptance: long,
		Target: domain.TargetRef{Kind: "flow", ID: "flow-1"}, Placement: "local", CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.CreateAssignment(ctx, a))

	asm := s.Assembler.(*SessionAssembler)
	asm.GoalRunes = 100
	asm.WindowRunes = 200
	ev, err := asm.Assemble(ctx, run, c, a)
	require.NoError(t, err)

	assert.True(t, ev.Terminal)
	assert.LessOrEqual(t, len([]rune(ev.GoalText)), 100, "goal window must be capped")
	assert.LessOrEqual(t, len([]rune(ev.SessionWindow)), 2*200+len("user: \nassistant: "), "session window must be capped, not full history")
	assert.Contains(t, ev.SessionWindow, "aaa", "the latest user text is present (bounded)")
	assert.NotContains(t, ev.SessionWindow, "RAW_TOOL_CALL_SECRET", "raw tool_call parts must be excluded")
}
