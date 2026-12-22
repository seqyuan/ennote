package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
)

// OrchestratorStore implements agentflow.FlowStore over the flow run repo.
// GetVersion resolves the frozen execution plan from the owning Session
// database (run_agent_flow.definition_json), never from mutable files or the
// removed global agent_flow_version tables.
type OrchestratorStore struct {
	Runs *AgentFlowRunRepo
}

func (s *OrchestratorStore) GetRun(ctx context.Context, runID string) (*domain.RunAgentFlow, error) {
	return s.Runs.GetRun(ctx, runID)
}

func (s *OrchestratorStore) GetVersion(ctx context.Context, versionID string) (*domain.AgentFlowVersion, error) {
	var definitionJSON, configDigest string
	err := s.Runs.DB.QueryRowContext(ctx, `SELECT definition_json, config_digest
		FROM run_agent_flow WHERE flow_version_id=? LIMIT 1`, versionID).
		Scan(&definitionJSON, &configDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("frozen flow definition is unavailable for %s", versionID)
	}
	if err != nil {
		return nil, err
	}
	var version int
	if _, revision, ok := strings.Cut(versionID, "@"); ok {
		_, _ = fmt.Sscanf(strings.TrimPrefix(revision, "v"), "%d", &version)
	}
	return &domain.AgentFlowVersion{
		ID: versionID, Version: version, ConfigDigest: configDigest,
		DefinitionJSON: json.RawMessage(definitionJSON),
	}, nil
}

func (s *OrchestratorStore) ListNodes(ctx context.Context, runID string) ([]*domain.RunAgentFlowNode, error) {
	return s.Runs.ListNodes(ctx, runID)
}

func (s *OrchestratorStore) UpdateNode(ctx context.Context, runID string, upd agentflow.NodeUpdate) error {
	_, err := s.Runs.UpdateNode(ctx, runID, NodeUpdate{
		TaskIndex: upd.TaskIndex, ExpectedStates: upd.ExpectedStates, SetState: upd.SetState,
		ChildRunID: upd.ChildRunID, ChildRunIDs: upd.ChildRunIDs, OutputRef: upd.OutputRef,
		GoalText: upd.GoalText, ErrorCode: upd.ErrorCode, AcceptanceVerdict: upd.AcceptanceVerdict,
		ClearErrorCode: upd.ClearErrorCode, ClearOutputRef: upd.ClearOutputRef,
		IncrementAttempts: upd.IncrementAttempts, FanOutInstances: upd.FanOutInstances,
		ResumeAt: upd.ResumeAt, HoldReason: upd.HoldReason, HoldCount: upd.HoldCount,
		HoldStartedAt: upd.HoldStartedAt, Worktree: upd.Worktree, ClearWorktree: upd.ClearWorktree,
	})
	if errors.Is(err, ErrFlowNodeStateConflict) {
		return agentflow.ErrCheckpointConflict
	}
	return err
}

func (s *OrchestratorStore) UpdateFlowState(ctx context.Context, runID string, state domain.FlowState,
	totalTokens int64, reason string) error {
	_, err := s.Runs.UpdateFlowState(ctx, runID, state, totalTokens, reason)
	return err
}

func (s *OrchestratorStore) AddTokenUsage(ctx context.Context, runID string, tokens int64) (int64, error) {
	return s.Runs.AddTokenUsage(ctx, runID, tokens)
}

func (s *OrchestratorStore) FoldChildUsage(ctx context.Context, runID, childID string, tokens int64) (int64, error) {
	return s.Runs.FoldChildUsage(ctx, runID, childID, tokens)
}

func (s *OrchestratorStore) AcquireOrchestratorEpoch(ctx context.Context, runID string) (int64, error) {
	return s.Runs.AcquireOrchestratorEpoch(ctx, runID)
}

func (s *OrchestratorStore) OrchestratorEpoch(ctx context.Context, runID string) (int64, error) {
	return s.Runs.OrchestratorEpoch(ctx, runID)
}

func (s *OrchestratorStore) SetCancelRequested(ctx context.Context, runID string) error {
	_, err := s.Runs.DB.ExecContext(ctx, `UPDATE run_agent_flow SET cancel_requested=1, updated_at=?
		WHERE run_id=?`, heroTime(time.Now().UTC()), runID)
	return err
}

func (s *OrchestratorStore) IsCancelRequested(ctx context.Context, runID string) (bool, error) {
	var value int
	err := s.Runs.DB.QueryRowContext(ctx, `SELECT cancel_requested FROM run_agent_flow WHERE run_id=?`, runID).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return value == 1, err
}

func (s *OrchestratorStore) SetAnchorRunning(ctx context.Context, runID string) error {
	return s.Runs.SetAnchorRunning(ctx, runID)
}

func (s *OrchestratorStore) TerminateAnchor(ctx context.Context, runID string, status domain.RunStatus, code, message string) error {
	return s.Runs.TerminateAnchor(ctx, runID, status, code, message)
}

// OrchestratorChildren implements agentflow.ChildProvider over the delegation
// substrate: one child Run per task via a single-item delegation group.
type OrchestratorChildren struct {
	DB          *sql.DB
	Delegations *DelegationRepo
	// Policies resolves the file-backed delegation policy for the root budget
	// ledger (V2); nil keeps the legacy global policy SQL path.
	Policies *fileconfig.PolicyStore
	// CancelExecution stops an executing child Run in-process (the run
	// coordinator's cancel). It is nil in tests and in substrates without an
	// in-process executor, and then a cancel is DB-only - which is why the
	// orchestrator re-reads the child's status instead of assuming a cancel
	// stopped it.
	CancelExecution func(ctx context.Context, runID string) error
}

// CreateTaskChild atomically materializes one task's single-item delegation
// group + child Run + budget reservation in ONE transaction, so a failure
// never leaks an orphaned group/item. Background mode keeps the flow anchor
// 'running' so the standard coordinator parent-wake machinery stays inert and
// the orchestrator owns the child lifecycle. The synthetic parent tool call
// id is unique per attempt. HeroMeta carries the frozen hero identity and
// definition from the flow node so delegation never reads global hero SQL.
func (c *OrchestratorChildren) CreateTaskChild(ctx context.Context, parentRunID, sessionID string,
	spec agentflow.ChildSpec) (agentflow.ChildInfo, error) {
	var heroMeta *DelegationHeroMeta
	if len(spec.HeroDefinitionJSON) > 0 {
		meta, err := delegationHeroMetaFromDefinition(spec.HeroVersionID, spec.HeroDefinitionJSON)
		if err != nil {
			return agentflow.ChildInfo{}, fmt.Errorf("freeze task hero meta: %w", err)
		}
		meta.Handle = spec.Handle
		if meta.DisplayName == "" {
			meta.DisplayName = spec.Handle
		}
		heroMeta = meta
	}
	item := CreateDelegationItemInput{
		Name:           spec.Handle,
		HeroVersionID:  spec.HeroVersionID,
		FrozenSkills:   append(domain.FrozenSkillRefs(nil), spec.Skills...),
		AssignmentJSON: json.RawMessage(fmt.Sprintf(`{"task":%q}`, spec.Assignment)),
		// OutputContract empty: the delegation admission resolves the frozen
		// Hero's contract; the typed payload still flows through submit_result.
		Budget:   spec.Budget,
		HeroMeta: heroMeta,
		Worktree: spec.Worktree,
	}
	toolCallID := "flow:" + parentRunID + ":" + spec.Handle + ":" + strconv.FormatInt(time.Now().UTC().UnixNano(), 10)
	tx, err := c.DB.BeginTx(ctx, nil)
	if err != nil {
		return agentflow.ChildInfo{}, err
	}
	defer tx.Rollback()
	group, items, err := createDelegationGroupTx(ctx, tx, CreateDelegationGroupInput{
		ParentRunID:      parentRunID,
		ParentToolCallID: toolCallID,
		Strategy:         domain.DelegationStrategySingle,
		Items:            []CreateDelegationItemInput{item},
	}, nil) // flow-local Heroes have no global kill-switch entry
	if err != nil {
		if errors.Is(err, ErrDelegationNotAuthorized) {
			return agentflow.ChildInfo{}, fmt.Errorf("%w: %w: create task delegation group",
				agentflow.ErrChildAdmissionRejected, err)
		}
		return agentflow.ChildInfo{}, fmt.Errorf("create task delegation group: %w", err)
	}
	child, err := createChildRunTx(ctx, tx, CreateChildRunInput{
		ParentRunID: parentRunID, ItemID: items[0].ID, SessionID: sessionID, Background: true,
		Policies: c.Policies,
	})
	if err != nil {
		return agentflow.ChildInfo{}, fmt.Errorf("create task child run: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return agentflow.ChildInfo{}, fmt.Errorf("commit task child: %w", err)
	}
	return agentflow.ChildInfo{RunID: child.ID, ItemID: items[0].ID, GroupID: group.ID}, nil
}

func (c *OrchestratorChildren) ChildRunStatus(ctx context.Context, runID string) (domain.RunStatus, error) {
	var status string
	err := c.DB.QueryRowContext(ctx, `SELECT status FROM agent_runs WHERE id=?`, runID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrRunNotFound
	}
	return domain.RunStatus(status), err
}

// ChildFailureCode reads the child's durable failure code. A missing row is not
// an error here: the caller only asks after observing a terminal status, and an
// absent code reads as "no classified failure" (the ordinary retry/fail path).
func (c *OrchestratorChildren) ChildFailureCode(ctx context.Context, runID string) (string, error) {
	var code sql.NullString
	err := c.DB.QueryRowContext(ctx, `SELECT error_code FROM agent_runs WHERE id=?`, runID).Scan(&code)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return code.String, nil
}

// ChildTerminalResult reads the folded submit_result from the delegation item.
func (c *OrchestratorChildren) ChildTerminalResult(ctx context.Context, runID string) (*domain.SubmitResult, error) {
	var resultJSON sql.NullString
	err := c.DB.QueryRowContext(ctx, `SELECT i.result_json FROM delegation_items i
		JOIN delegation_item_attempts a ON a.item_id=i.id AND a.child_run_id=?
		WHERE i.child_run_id=?`, runID, runID).Scan(&resultJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !resultJSON.Valid || resultJSON.String == "" {
		return nil, nil
	}
	var result domain.SubmitResult
	if err := json.Unmarshal([]byte(resultJSON.String), &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// ChildUsage reads the child's consumed tokens from its run_budgets ledger.
func (c *OrchestratorChildren) ChildUsage(ctx context.Context, runID string) (domain.RunBudgetUsage, error) {
	var usage domain.RunBudgetUsage
	err := c.DB.QueryRowContext(ctx, `SELECT consumed_model_calls, consumed_tool_calls, consumed_tokens,
		consumed_output_tokens, consumed_cost_usd_micros FROM run_budgets WHERE run_id=?`, runID).
		Scan(&usage.ModelCalls, &usage.ToolCalls, &usage.Tokens, &usage.OutputTokens, &usage.CostMicros)
	if errors.Is(err, sql.ErrNoRows) {
		return usage, nil
	}
	return usage, err
}

// CancelChildRun cancels a child Run on BOTH channels it lives on: the durable
// row and the in-process execution.
//
// The row write alone is not a cancel. It marks the child cancelled but leaves an
// already-executing Run looping to completion in the same workspace, so a retry
// deciding on the row would dispatch a second child next to it. CancelExecution
// is the coordinator's cancel, which stops that execution; it is called even when
// the row write failed, because the run may still be live.
//
// A child that settled on its own refuses the row transition (ErrInvalidRunState);
// that is not a cancel failure, it is a race the caller resolves by re-reading the
// status, and the error is returned rather than swallowed.
func (c *OrchestratorChildren) CancelChildRun(ctx context.Context, runID string) error {
	dbErr := (&RunRepo{DB: c.DB}).Cancel(ctx, runID)
	var execErr error
	if c.CancelExecution != nil {
		if err := c.CancelExecution(ctx, runID); err != nil && !errors.Is(err, ErrRunNotFound) {
			execErr = err
		}
	}
	return errors.Join(dbErr, execErr)
}

// ListRecoverableRuns returns every non-terminal meta-Run id for startup
// recovery.
func (r *AgentFlowRunRepo) ListRecoverableRuns(ctx context.Context) ([]string, error) {
	rows, err := r.DB.QueryContext(ctx, `SELECT run_id FROM run_agent_flow
		WHERE state IN ('pending','running') ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *OrchestratorStore) GetConvergenceRounds(ctx context.Context, runID string) (map[string]int, error) {
	return s.Runs.GetConvergenceRounds(ctx, runID)
}

func (s *OrchestratorStore) SetConvergenceRounds(ctx context.Context, runID string, rounds map[string]int) error {
	return s.Runs.SetConvergenceRounds(ctx, runID, rounds)
}

func (s *OrchestratorStore) CommitConvergenceRound(ctx context.Context, runID string, rounds map[string]int, resets []agentflow.NodeUpdate) error {
	converted := make([]NodeUpdate, 0, len(resets))
	for _, upd := range resets {
		converted = append(converted, NodeUpdate{
			TaskIndex: upd.TaskIndex, ExpectedStates: upd.ExpectedStates, SetState: upd.SetState,
			ChildRunID: upd.ChildRunID, ChildRunIDs: upd.ChildRunIDs, OutputRef: upd.OutputRef,
			GoalText: upd.GoalText, ErrorCode: upd.ErrorCode, AcceptanceVerdict: upd.AcceptanceVerdict,
			ClearErrorCode: upd.ClearErrorCode, ClearOutputRef: upd.ClearOutputRef,
			IncrementAttempts: upd.IncrementAttempts, FanOutInstances: upd.FanOutInstances,
			ResumeAt: upd.ResumeAt, HoldReason: upd.HoldReason, HoldCount: upd.HoldCount,
			HoldStartedAt: upd.HoldStartedAt, Worktree: upd.Worktree, ClearWorktree: upd.ClearWorktree,
		})
	}
	return s.Runs.CommitConvergenceRound(ctx, runID, rounds, converted)
}

// Checkpoint CAS: the durable write of one task node, next to the FlowStore
// adapter that exposes it to the orchestrator. It lives here rather than in
// agent_flow_runs.go so the write, its NodeUpdate modes and the adapter that
// translates agentflow.NodeUpdate stay in one file.

// NodeUpdate is a CAS checkpoint mutation: the node moves from expectedState
// (or any state when empty) to the provided terminal/running state.
type NodeUpdate struct {
	TaskIndex      int
	ExpectedStates []domain.FlowNodeState
	SetState       domain.FlowNodeState
	ChildRunID     string
	ChildRunIDs    []string
	OutputRef      json.RawMessage
	GoalText       string
	ErrorCode      string
	// AcceptanceVerdict is tri-state, because one SQL write cannot express
	// "leave it", "clear it" and "set it" at once:
	//   nil            -> leave the column alone (dispatch, cancel, re-dispatch)
	//   non-nil, empty -> clear it (a node reset to pending must not keep a
	//                     stale verdict)
	//   non-nil, value -> write it (the acceptance fold, in the checkpoint CAS)
	// A plain COALESCE cannot express "clear", and an unconditional write would
	// clear verdicts on every unrelated update.
	AcceptanceVerdict *json.RawMessage
	// ClearErrorCode un-records error_code: COALESCE cannot clear, and a reset node must not look failed.
	ClearErrorCode bool
	// ClearOutputRef un-records output_ref for the same reason: a re-dispatched
	// node must not still carry the previous attempt's result as its checkpoint,
	// or a dependent would resolve {task.X.output} from a failed attempt.
	ClearOutputRef bool
	// IncrementAttempts spends one retry attempt in the SAME CAS that resets the
	// node. One write is what makes the budget durable: a crash after the reset
	// can neither lose the increment (the attempt would be re-granted on resume)
	// nor apply it twice.
	IncrementAttempts bool
	// FanOutInstances is tri-state: nil leaves the column alone, non-nil writes
	// the full per-instance slice (an empty slice clears it to '[]').
	FanOutInstances *[]domain.FlowFanOutInstance
	// ResumeAt is tri-state: nil leaves, non-nil zero clears (NULL), non-nil
	// instant writes the hold dispatch gate.
	ResumeAt *time.Time
	// HoldReason writes the infra hold kind; empty leaves the column alone.
	HoldReason string
	// HoldCount is tri-state: nil leaves, non-nil writes the counter.
	HoldCount *int
	// HoldStartedAt is tri-state like ResumeAt (the first-hold wall-clock baseline).
	HoldStartedAt *time.Time
	// Worktree records the writer task's linked-worktree execution fact in the
	// same CAS that records its child id. nil leaves the column alone; a non-nil
	// value writes it. ClearWorktree un-records it in the terminal CAS.
	Worktree      *domain.FlowWorktree
	ClearWorktree bool
}

// UpdateNode applies a checkpoint mutation and returns the node when the CAS
// matched. It fails with ErrFlowNodeStateConflict otherwise.
func (r *AgentFlowRunRepo) UpdateNode(ctx context.Context, runID string, upd NodeUpdate) (*domain.RunAgentFlowNode, error) {
	res, err := execNodeUpdate(ctx, r.DB, runID, upd)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrFlowNodeStateConflict
	}
	return r.GetNode(ctx, runID, upd.TaskIndex)
}

// sqlExecer is the statement surface shared by *sql.DB and *sql.Tx, so the
// checkpoint CAS runs identically standalone or inside a transaction.
type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// execNodeUpdate builds and runs the checkpoint CAS on exec (a DB or a Tx). A
// zero-row match travels in the result, not as an error: a standalone UpdateNode
// turns it into ErrFlowNodeStateConflict, while a convergence reset treats it as
// a benign lost CAS.
func execNodeUpdate(ctx context.Context, exec sqlExecer, runID string, upd NodeUpdate) (sql.Result, error) {
	expected := ""
	if len(upd.ExpectedStates) > 0 {
		quoted := make([]string, 0, len(upd.ExpectedStates))
		for _, s := range upd.ExpectedStates {
			quoted = append(quoted, fmt.Sprintf("'%s'", s))
		}
		expected = " AND terminal_state IN (" + strings.Join(quoted, ",") + ")"
	}
	now := heroTime(time.Now().UTC())
	outputRef := ""
	if len(upd.OutputRef) > 0 {
		outputRef = string(upd.OutputRef)
	}
	childRunIDsJSON := ""
	if len(upd.ChildRunIDs) > 0 {
		if encoded, err := json.Marshal(upd.ChildRunIDs); err == nil {
			childRunIDsJSON = string(encoded)
		}
	}
	// Tri-state verdict: the column is NOT NULL, so "clear" writes '' and "leave" keeps it.
	setVerdict := 0
	verdict := ""
	if upd.AcceptanceVerdict != nil {
		setVerdict = 1
		verdict = string(*upd.AcceptanceVerdict)
	}
	// error_code has two ways to be left alone and one to be cleared:
	// ClearErrorCode writes '', a non-empty ErrorCode writes that code, and
	// neither keeps the current value.
	clearErrorCode := 0
	if upd.ClearErrorCode {
		clearErrorCode = 1
	}
	clearOutputRef := 0
	if upd.ClearOutputRef {
		clearOutputRef = 1
	}
	spendAttempt := 0
	if upd.IncrementAttempts {
		spendAttempt = 1
	}
	setInstances := 0
	instancesJSON := "[]"
	if upd.FanOutInstances != nil {
		setInstances = 1
		if encoded, err := json.Marshal(*upd.FanOutInstances); err == nil {
			instancesJSON = string(encoded)
		}
	}
	setResume, resumeVal := nullableTimePtr(upd.ResumeAt)
	setHoldStarted, holdStartedVal := nullableTimePtr(upd.HoldStartedAt)
	setHoldCount := 0
	holdCountVal := 0
	if upd.HoldCount != nil {
		setHoldCount = 1
		holdCountVal = *upd.HoldCount
	}
	setWorktree := 0
	worktreeJSON := ""
	if upd.Worktree != nil {
		setWorktree = 1
		if encoded, err := json.Marshal(upd.Worktree); err == nil {
			worktreeJSON = string(encoded)
		}
	}
	clearWorktree := 0
	if upd.ClearWorktree {
		clearWorktree = 1
	}
	// The node CAS already prevents two orchestrators claiming the SAME node; the
	// epoch additionally stops a superseded one claiming a DIFFERENT ready node,
	// which its own in-flight view would then budget and parallelise wrongly.
	epochClause, epochArgs := flowEpochGuard(ctx, "run_agent_flow_nodes", "run_id")
	return exec.ExecContext(ctx, `UPDATE run_agent_flow_nodes SET
		terminal_state=?, child_run_id=COALESCE(?, child_run_id),
		child_run_ids_json=CASE WHEN ?='' THEN child_run_ids_json ELSE ? END,
		output_ref=CASE WHEN ?=1 THEN NULL ELSE COALESCE(?, output_ref) END,
		goal_text=COALESCE(?, goal_text),
		error_code=CASE WHEN ?=1 THEN NULL ELSE COALESCE(?, error_code) END,
		acceptance_verdict=CASE WHEN ?=1 THEN ? ELSE acceptance_verdict END,
		attempts=attempts+?,
		fan_out_instances=CASE WHEN ?=1 THEN ? ELSE fan_out_instances END,
		resume_at=CASE WHEN ?=1 THEN ? ELSE resume_at END,
		hold_reason=COALESCE(?, hold_reason),
		hold_count=CASE WHEN ?=1 THEN ? ELSE hold_count END,
		hold_started_at=CASE WHEN ?=1 THEN ? ELSE hold_started_at END,
		worktree_json=CASE WHEN ?=1 THEN '' WHEN ?=1 THEN ? ELSE worktree_json END,
		finished_at=CASE WHEN ? IS NULL THEN finished_at ELSE ? END
		WHERE run_id=? AND task_index=?`+expected+epochClause,
		append([]any{
			upd.SetState, nullableOrNil(upd.ChildRunID), childRunIDsJSON, childRunIDsJSON,
			clearOutputRef, nullableOrNil(outputRef), nullableOrNil(upd.GoalText),
			clearErrorCode, nullableOrNil(upd.ErrorCode),
			setVerdict, verdict, spendAttempt,
			setInstances, instancesJSON,
			setResume, resumeVal, nullableOrNil(upd.HoldReason),
			setHoldCount, holdCountVal, setHoldStarted, holdStartedVal,
			clearWorktree, setWorktree, worktreeJSON,
			nullableOrNil(now), nullableOrNil(now), runID, upd.TaskIndex,
		}, epochArgs...)...)
}

var (
	ErrFlowNodeStateConflict = errors.New("flow node state conflict")
)

// nullableTime expresses the tri-state of a nullable timestamp column for the
// checkpoint CAS: nil leaves the column alone (set=0), a non-nil zero time
// clears it to NULL (set=1, val=nil), and a non-nil instant writes it.
func nullableTimePtr(value *time.Time) (int, any) {
	if value == nil {
		return 0, nil
	}
	if value.IsZero() {
		return 1, nil
	}
	return 1, heroTime(value.UTC())
}
