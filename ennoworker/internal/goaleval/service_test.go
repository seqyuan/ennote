package goaleval

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/llm"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeProvider struct {
	req   domain.CompletionRequest
	calls int
	fn    func(ctx context.Context, req domain.CompletionRequest) (domain.Completion, error)
}

func (p *fakeProvider) Stream(ctx context.Context, req domain.CompletionRequest, _ llm.StreamSink) (domain.Completion, error) {
	p.req = req
	p.calls++
	return p.fn(ctx, req)
}

func (p *fakeProvider) Capabilities() llm.ModelCapabilities { return llm.ModelCapabilities{} }

func textCompletion(text string, outputTokens int64) domain.Completion {
	return domain.Completion{
		Content: []domain.ContentBlock{{Kind: domain.ContentText, Text: text}},
		Usage:   domain.Usage{OutputTokens: outputTokens},
	}
}

type fakeAssembler struct{ ev Evidence }

func (a fakeAssembler) Assemble(context.Context, *domain.AgentRun, domain.Commitment, domain.Assignment) (Evidence, error) {
	return a.ev, nil
}

type fakeRuntime struct{}

func (fakeRuntime) Resolve(context.Context, *domain.AgentRun) (domain.ModelRuntimeSnapshot, error) {
	return domain.ModelRuntimeSnapshot{APIModel: "fast-model", ModelProfileID: "mp-1"}, nil
}

func boundedEvidence() Evidence {
	return Evidence{
		Terminal:      true,
		GoalDigest:    "goal-1",
		GoalText:      "all tests green and the report reads correctly",
		TerminalFacts: "verdict producer=holds reviewer=unverified",
		SessionWindow: "user: ship it; assistant: done",
		Verdicts:      []domain.AcceptanceResult{domain.AcceptanceHolds, domain.AcceptanceUnverified},
		Facts: domain.GoalEvalFacts{
			VerdictHandles: map[string]domain.AcceptanceResult{"producer": domain.AcceptanceHolds, "reviewer": domain.AcceptanceUnverified},
		},
	}
}

func evalFixture(t *testing.T) (*store.CoordinationRepo, domain.Commitment, domain.Assignment) {
	t.Helper()
	db, err := store.OpenCoordination(filepath.Join(t.TempDir(), "coordination.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	repo := store.NewCoordinationRepo(db)
	ctx := context.Background()
	c := domain.Commitment{
		ID: "c1", SessionID: "s1", Title: "goal", Acceptance: "all tests green",
		State: domain.CommitmentAccepted, AutoContinuation: true, CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.CreateCommitment(ctx, c))
	a := domain.Assignment{
		ID: "a1", CommitmentID: "c1", ProjectID: "p1", SessionID: "s1", Goal: "g", Acceptance: "all tests green",
		Target: domain.TargetRef{Kind: "run", ID: "r1"}, CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.CreateAssignment(ctx, a))
	return repo, c, a
}

func newTestService(repo *store.CoordinationRepo, provider llm.Provider, ev Evidence) *Service {
	return &Service{
		Coordination: repo,
		Assembler:    fakeAssembler{ev: ev},
		Runtime:      fakeRuntime{},
		Providers:    func(domain.ModelRuntimeSnapshot) (llm.Provider, error) { return provider, nil },
		Deadline:     time.Second,
		Now:          func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
}

func readLastEval(t *testing.T, repo *store.CoordinationRepo, id string) domain.GoalEvaluation {
	t.Helper()
	c, err := repo.GetCommitment(context.Background(), id)
	require.NoError(t, err)
	require.NotNil(t, c.LastEval, "last_eval must be written")
	var eval domain.GoalEvaluation
	require.NoError(t, json.Unmarshal(c.LastEval, &eval))
	return eval
}

// TestEvaluatorZeroToolsNonThinking pins the call shape: no tools, no thinking,
// temperature 0, bounded output, and the goal carried as untrusted user data —
// never in the system channel.
func TestEvaluatorZeroToolsNonThinking(t *testing.T) {
	repo, c, a := evalFixture(t)
	provider := &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
		return textCompletion(`{"kind":"met"}`, 10), nil
	}}
	s := newTestService(repo, provider, boundedEvidence())
	s.evaluateCommitment(context.Background(), &domain.AgentRun{SessionID: "s1"}, c, a, boundedEvidence())

	req := provider.req
	assert.Nil(t, req.Tools, "evaluator must have zero tools")
	assert.Nil(t, req.Reasoning, "evaluator must be non-thinking")
	require.NotNil(t, req.Temperature)
	assert.Equal(t, 0.0, *req.Temperature)
	assert.Equal(t, defaultMaxOutputTokens, req.MaxTokens)
	require.Len(t, req.Messages, 2)
	assert.Equal(t, domain.RoleSystem, req.Messages[0].Role)
	assert.Equal(t, domain.RoleUser, req.Messages[1].Role)
	assert.NotContains(t, req.Messages[0].Content[0].Text, "<untrusted_goal>", "goal must not enter the system channel")
	assert.Contains(t, req.Messages[1].Content[0].Text, "<untrusted_goal>")
}

func TestEvaluatorMetJudgment(t *testing.T) {
	repo, c, a := evalFixture(t)
	provider := &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
		return textCompletion(`{"kind":"met","rationale":"looks done"}`, 12), nil
	}}
	s := newTestService(repo, provider, boundedEvidence())
	s.evaluateCommitment(context.Background(), &domain.AgentRun{SessionID: "s1"}, c, a, boundedEvidence())
	eval := readLastEval(t, repo, "c1")
	assert.Equal(t, domain.GoalEvalOK, eval.Status)
	assert.Equal(t, domain.GoalEvalMet, eval.Kind)
	assert.Empty(t, eval.Blocker)
	assert.Equal(t, 12, eval.OutputTokens)
	assert.Equal(t, "mp-1", eval.ModelProfileID)
	assert.NotEmpty(t, eval.EvidenceDigest)
}

// TestEvaluatorFailClosed pins every failure direction: timeout and provider
// error stop without retry; garbage and hallucinated citations are re-evaluated
// exactly once and then stop fail-closed. None produces a usable judgment.
func TestEvaluatorFailClosed(t *testing.T) {
	t.Run("timeout is not retried", func(t *testing.T) {
		repo, c, a := evalFixture(t)
		provider := &fakeProvider{fn: func(ctx context.Context, _ domain.CompletionRequest) (domain.Completion, error) {
			<-ctx.Done()
			return domain.Completion{}, ctx.Err()
		}}
		s := newTestService(repo, provider, boundedEvidence())
		s.Deadline = 20 * time.Millisecond
		s.evaluateCommitment(context.Background(), &domain.AgentRun{SessionID: "s1"}, c, a, boundedEvidence())
		eval := readLastEval(t, repo, "c1")
		assert.Equal(t, domain.GoalEvalTimeout, eval.Status)
		assert.Empty(t, eval.Kind)
		assert.Equal(t, 1, provider.calls, "timeout must not retry")
	})

	t.Run("provider error is not retried", func(t *testing.T) {
		repo, c, a := evalFixture(t)
		provider := &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
			return domain.Completion{}, assert.AnError
		}}
		s := newTestService(repo, provider, boundedEvidence())
		s.evaluateCommitment(context.Background(), &domain.AgentRun{SessionID: "s1"}, c, a, boundedEvidence())
		eval := readLastEval(t, repo, "c1")
		assert.Equal(t, domain.GoalEvalProviderFailed, eval.Status)
		assert.Equal(t, 1, provider.calls)
	})

	t.Run("garbage output replays once then stops", func(t *testing.T) {
		repo, c, a := evalFixture(t)
		provider := &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
			return textCompletion("not json at all", 5), nil
		}}
		s := newTestService(repo, provider, boundedEvidence())
		s.evaluateCommitment(context.Background(), &domain.AgentRun{SessionID: "s1"}, c, a, boundedEvidence())
		eval := readLastEval(t, repo, "c1")
		assert.Equal(t, domain.GoalEvalInvalidOutput, eval.Status)
		assert.Equal(t, 2, provider.calls, "garbage is re-evaluated exactly once")
	})

	t.Run("hallucinated citation replays once then stops", func(t *testing.T) {
		repo, c, a := evalFixture(t)
		provider := &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
			return textCompletion(`{"kind":"blocked","blocker":"goal_not_met_yet","evidence":[{"source":"verdict:ghost","ref":"holds"}]}`, 20), nil
		}}
		s := newTestService(repo, provider, boundedEvidence())
		s.evaluateCommitment(context.Background(), &domain.AgentRun{SessionID: "s1"}, c, a, boundedEvidence())
		eval := readLastEval(t, repo, "c1")
		assert.Equal(t, domain.GoalEvalInvalidOutput, eval.Status)
		assert.Equal(t, 2, provider.calls)
	})
}

// TestEvaluatorHallucinationRateZero pins that a judgment citing a real fact is
// accepted while any unresolvable citation is rejected, at the service boundary.
func TestEvaluatorHallucinationRateZero(t *testing.T) {
	cases := []struct {
		name       string
		evidence   string
		wantStatus domain.GoalEvalStatus
	}{
		{"real verdict", `[{"source":"verdict:producer","ref":"holds"}]`, domain.GoalEvalOK},
		{"ghost verdict", `[{"source":"verdict:ghost","ref":"holds"}]`, domain.GoalEvalInvalidOutput},
		{"ghost assignment", `[{"source":"assignment:ghost.submit_result","ref":"x"}]`, domain.GoalEvalInvalidOutput},
		{"ghost artifact", `[{"source":"artifact:ghost.csv","ref":"x"}]`, domain.GoalEvalInvalidOutput},
		{"unknown source", `[{"source":"memory:x","ref":"y"}]`, domain.GoalEvalInvalidOutput},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, c, a := evalFixture(t)
			body := `{"kind":"blocked","blocker":"goal_not_met_yet","evidence":` + tc.evidence + `}`
			provider := &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
				return textCompletion(body, 20), nil
			}}
			s := newTestService(repo, provider, boundedEvidence())
			s.evaluateCommitment(context.Background(), &domain.AgentRun{SessionID: "s1"}, c, a, boundedEvidence())
			eval := readLastEval(t, repo, "c1")
			assert.Equal(t, tc.wantStatus, eval.Status)
		})
	}
}

func TestEvaluatorBudgetExceeded(t *testing.T) {
	repo, c, a := evalFixture(t)
	provider := &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
		return textCompletion(`{"kind":"met"}`, 10), nil
	}}
	s := newTestService(repo, provider, boundedEvidence())
	s.TokenCeiling = 1 // far below the bounded input estimate
	s.evaluateCommitment(context.Background(), &domain.AgentRun{SessionID: "s1"}, c, a, boundedEvidence())
	eval := readLastEval(t, repo, "c1")
	assert.Equal(t, domain.GoalEvalBudgetExceeded, eval.Status)
	assert.Equal(t, 0, provider.calls, "over ceiling must not call the model")
}

// TestEvaluatorWritesOnlyManagementPlane pins that the evaluator changes only
// last_eval: the Commitment state and evidence are untouched, and a deterministic
// provider yields a replayable judgment.
func TestEvaluatorWritesOnlyManagementPlane(t *testing.T) {
	repo, c, a := evalFixture(t)
	provider := &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
		return textCompletion(`{"kind":"blocked","blocker":"goal_not_met_yet","evidence":[{"source":"verdict:reviewer","ref":"unverified"}]}`, 20), nil
	}}
	s := newTestService(repo, provider, boundedEvidence())
	ctx := context.Background()
	s.evaluateCommitment(ctx, &domain.AgentRun{SessionID: "s1"}, c, a, boundedEvidence())
	first := readLastEval(t, repo, "c1")

	after, err := repo.GetCommitment(ctx, "c1")
	require.NoError(t, err)
	assert.Equal(t, domain.CommitmentAccepted, after.State, "state must not change")
	assert.Equal(t, "{}", string(after.Evidence), "evidence must not change")

	// Replay: the same evidence and a deterministic provider give the same judgment.
	s.evaluateCommitment(ctx, &domain.AgentRun{SessionID: "s1"}, c, a, boundedEvidence())
	second := readLastEval(t, repo, "c1")
	assert.Equal(t, first.Kind, second.Kind)
	assert.Equal(t, first.Blocker, second.Blocker)
	assert.Equal(t, first.Evidence, second.Evidence)
	assert.Equal(t, first.EvidenceDigest, second.EvidenceDigest)
}

// TestEvaluateSettledOptInFilter pins the trigger surface: only accepted opt-in
// Commitments with a terminal latest Assignment are evaluated.
func TestEvaluateSettledOptInFilter(t *testing.T) {
	repo, _, _ := evalFixture(t) // c1 opt-in accepted, terminal evidence
	ctx := context.Background()
	// A non-opt-in commitment in the same session must not be evaluated.
	require.NoError(t, repo.CreateCommitment(ctx, domain.Commitment{
		ID: "c2", SessionID: "s1", Title: "no opt-in", Acceptance: "y",
		State: domain.CommitmentAccepted, CreatedAt: time.Now().UTC(),
	}))
	require.NoError(t, repo.CreateAssignment(ctx, domain.Assignment{
		ID: "a2", CommitmentID: "c2", SessionID: "s1", Target: domain.TargetRef{Kind: "run", ID: "r2"}, CreatedAt: time.Now().UTC(),
	}))
	provider := &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
		return textCompletion(`{"kind":"met"}`, 10), nil
	}}
	s := newTestService(repo, provider, boundedEvidence())
	require.NoError(t, s.EvaluateSettled(ctx, &domain.AgentRun{SessionID: "s1"}))

	assert.NotNil(t, readLastEval(t, repo, "c1").Status)
	c2, err := repo.GetCommitment(ctx, "c2")
	require.NoError(t, err)
	assert.Nil(t, c2.LastEval, "non-opt-in commitment is not evaluated")
	assert.Equal(t, 1, provider.calls)
}

func TestEvaluateSettledSkipsNonTerminal(t *testing.T) {
	repo, _, _ := evalFixture(t)
	provider := &fakeProvider{fn: func(context.Context, domain.CompletionRequest) (domain.Completion, error) {
		return textCompletion(`{"kind":"met"}`, 10), nil
	}}
	ev := boundedEvidence()
	ev.Terminal = false
	s := newTestService(repo, provider, ev)
	require.NoError(t, s.EvaluateSettled(context.Background(), &domain.AgentRun{SessionID: "s1"}))
	c1, err := repo.GetCommitment(context.Background(), "c1")
	require.NoError(t, err)
	assert.Nil(t, c1.LastEval, "a non-terminal assignment is not evaluated")
	assert.Equal(t, 0, provider.calls)
}
