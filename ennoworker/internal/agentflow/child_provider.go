package agentflow

import (
	"context"
	"encoding/json"
	"errors"
	"time"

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
	// Worktree, when set, is the isolated linked-worktree assignment the child
	// must execute in. It is carried on the delegation item so the executor
	// swaps the workspace root to Worktree.Root instead of the shared canonical
	// workspace. nil keeps the canonical-workspace path.
	Worktree *domain.FlowWorktree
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

// NodeUpdate mirrors the checkpoint mutation the store applies.
type NodeUpdate struct {
	TaskIndex      int
	ExpectedStates []domain.FlowNodeState
	SetState       domain.FlowNodeState
	ChildRunID     string
	ChildRunIDs    []string
	OutputRef      json.RawMessage
	GoalText       string
	ErrorCode      string
	// AcceptanceVerdict is tri-state: nil leaves the column alone, a non-nil
	// empty value clears it (a node reset to pending must not keep a stale
	// verdict), and a non-nil value writes it in the same CAS as SetState.
	AcceptanceVerdict *json.RawMessage
	// ClearErrorCode un-records the failure code. It exists for a checkpoint
	// reset: COALESCE cannot clear, and a retried node must not still look
	// failed by acceptance.
	ClearErrorCode bool
	// ClearOutputRef un-records the checkpoint output. It exists for the same
	// reset: a re-dispatched node must not expose the previous attempt's result
	// as its checkpoint ({task.X.output} would read a failed attempt).
	ClearOutputRef bool
	// IncrementAttempts spends one retry attempt in the same CAS as the reset, so
	// the budget is durable and a resume can never re-grant an attempt.
	IncrementAttempts bool
	// FanOutInstances is tri-state: nil leaves the column alone, a non-nil value
	// writes the full per-instance slice (an empty slice clears it to '[]'). The
	// fan_out runtime writes it in the same CAS that records each instance's
	// child id and state, so a cancel or resume reads the latest instance set.
	FanOutInstances *[]domain.FlowFanOutInstance
	// Infra-hold writes: ResumeAt/HoldStartedAt are tri-state (nil leaves, zero
	// clears to NULL, an instant writes); HoldReason empty leaves; HoldCount nil
	// leaves. holdTask writes them in the CAS that delays the node.
	ResumeAt      *time.Time
	HoldReason    string
	HoldCount     *int
	HoldStartedAt *time.Time
	// Worktree records the writer task's linked-worktree assignment in the same
	// CAS that records its child id. nil leaves the column alone; a non-nil
	// value writes it. Dispatch sets it when isolation provisions a worktree.
	Worktree *domain.FlowWorktree
	// ClearWorktree un-records the assignment in the terminal CAS (settled
	// merged / discarded): a settled node must not still claim a worktree that
	// settlement removed. A retry or hold keeps it for the provisioner to reuse.
	ClearWorktree bool
}
