package agentflow

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// ChildSpec is one task's child Run request.
type ChildSpec struct {
	Handle        string
	HeroVersionID string
	// Skills are the task-level additive preload Skills frozen on the flow
	// node, including the content digest pinned at freeze time. They
	// supplement, but never replace or widen, the Hero policy.
	Skills domain.FrozenSkillRefs
	// HeroDefinitionJSON is the full resolved HeroDefinition frozen at Run
	// start. It is passed to child Run materialization so delegation never
	// re-reads mutable Hero files or the removed global hero SQL.
	HeroDefinitionJSON json.RawMessage
	Assignment         string
	Budget             domain.BudgetCeilingJSON
}

// ChildInfo identifies the materialized child Run.
type ChildInfo struct {
	RunID   string
	ItemID  string
	GroupID string
}

// ErrChildAdmissionRejected reports that the substrate refused to admit the
// child at all (delegation policy, budget ceiling, output contract, invocation
// or concurrency limit) - as opposed to failing while materializing it. It says
// nothing about WHICH admission rule refused: one sentinel covers them all, so
// a classifier must not name a specific cause. The wrapped message carries the
// substrate's own observation.
var ErrChildAdmissionRejected = errors.New("child admission rejected")

// ChildProvider wraps the delegation substrate.
//
// CreateTaskChild must wrap an admission refusal with ErrChildAdmissionRejected
// (alongside the substrate's own sentinel, so both errors.Is targets hold).
// Returning a bare error there is not a neutral choice: the orchestrator then
// classifies a deterministic refusal as a generic creation failure, and the
// author is told "the child could not be created" instead of "the Hero refused
// it". This binds every implementation, including test doubles.
//
// CancelChildRun is one fact, not two: it must both record the cancellation
// durably AND stop the in-process execution of the child. A DB-only cancel
// leaves an executing Run looping to completion, so a retry would start a second
// child for the same node in the same workspace. After it returns, the child's
// status must be observably terminal (or becoming so); the flow re-reads the
// status instead of assuming it.
type ChildProvider interface {
	CreateTaskChild(ctx context.Context, parentRunID, sessionID string, spec ChildSpec) (ChildInfo, error)
	ChildRunStatus(ctx context.Context, runID string) (domain.RunStatus, error)
	// ChildFailureCode reads the durable failure code of a settled child Run
	// (agent_runs.error_code), or "" when it has none. ChildRunStatus drops this
	// code on purpose (it answers "did it settle"), so the orchestrator needs a
	// second read to classify WHY a failed child failed: an infrastructure
	// failure (rate-limit / credential) is held and re-dispatched without spending
	// a retry attempt, while a product verdict is not retried at all.
	ChildFailureCode(ctx context.Context, runID string) (string, error)
	ChildTerminalResult(ctx context.Context, runID string) (*domain.SubmitResult, error)
	ChildUsage(ctx context.Context, runID string) (domain.RunBudgetUsage, error)
	CancelChildRun(ctx context.Context, runID string) error
}
