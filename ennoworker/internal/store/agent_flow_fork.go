package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// FlowRunSnapshot is the frozen execution plan of a meta-Run, read for a fork:
// the run record plus the immutable definition and revision digest the fork
// reuses verbatim. A fork never re-freezes heroes or re-reads mutable files — the
// per-node frozen snapshots already live in the source run's node rows.
type FlowRunSnapshot struct {
	Run            *domain.RunAgentFlow
	DefinitionJSON json.RawMessage
	ConfigDigest   string
}

// GetRunSnapshot loads a run together with its frozen definition_json and
// config_digest, which GetRun deliberately omits (the execution path reads them
// only at freeze). A fork needs them to seed the new run with the same revision.
// A row whose definition or digest is missing (legacy / unreadable) is an error
// the fork path names, never a silently empty plan.
func (r *AgentFlowRunRepo) GetRunSnapshot(ctx context.Context, runID string) (*FlowRunSnapshot, error) {
	run, err := r.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	var definition, digest sql.NullString
	if err := r.DB.QueryRowContext(ctx,
		`SELECT definition_json, config_digest FROM run_agent_flow WHERE run_id=?`, runID).
		Scan(&definition, &digest); err != nil {
		return nil, err
	}
	if !definition.Valid || definition.String == "" || !digest.Valid || digest.String == "" {
		return nil, fmt.Errorf("flow run %s has no readable frozen revision", runID)
	}
	return &FlowRunSnapshot{
		Run:            run,
		DefinitionJSON: json.RawMessage(definition.String),
		ConfigDigest:   digest.String,
	}, nil
}

// createFlowAnchor materializes the anchor transcript (one private system message
// + one host turn) and the top-level Host agent run a meta-Run hangs off. Shared
// by CreateFlowRun and ForkFlowRun so a forked run is born with the same anchor
// invariants (an agent run needs a turn; the session busy constraint applies). The
// anchor is born running: a row with an end and no beginning is not a self-consistent Run.
func createFlowAnchor(ctx context.Context, tx *sql.Tx, sessionID, runID string, def *domain.FlowDefinition, timestamp string) error {
	messageID := uuid.NewString()
	turnID := uuid.NewString()
	messageSeq, err := nextMessageSeq(ctx, tx, sessionID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO messages
		(id,session_id,parent_message_id,role,status,speaker_kind,speaker_snapshot_json,visibility,created_at,seq)
		VALUES(?,?,NULL,'user','complete','system','{"kind":"system","displayName":"System"}','private',?,?)`,
		messageID, sessionID, timestamp, messageSeq); err != nil {
		return fmt.Errorf("create flow anchor message: %w", err)
	}
	if err := insertMessageParts(ctx, tx, messageID, []domain.ContentBlock{{
		Kind: domain.ContentText,
		Text: fmt.Sprintf("Agent Flow %s v%d started.", def.ID, def.Version),
	}}); err != nil {
		return fmt.Errorf("create flow anchor message parts: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO turns
		(id,session_id,client_request_id,user_message_id,base_message_id,status,
		 input_message_id,input_kind,target_kind,context_mode,reply_to_json,created_at,updated_at)
		VALUES(?,?,?,?,NULL,'pending',?,'user_message','host','task_only','[]',?,?)`,
		turnID, sessionID, "agent-flow:"+runID, messageID, messageID, timestamp, timestamp); err != nil {
		return fmt.Errorf("create flow anchor turn: %w", err)
	}
	// The anchor freezes the session default model profile id so child Runs with
	// mode=inherit resolve their model from the parent (the delegation substrate contract).
	var modelProfileID string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(default_model_profile_id, '') FROM sessions WHERE id=?`,
		sessionID).Scan(&modelProfileID); err != nil {
		return err
	}
	anchorConfig := map[string]any{}
	if modelProfileID != "" {
		anchorConfig["modelProfileId"] = modelProfileID
	}
	anchorConfigJSON, _ := json.Marshal(anchorConfig)
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_runs
		(id, turn_id, session_id, run_kind, base_message_id, attempt, status, requested_config_json,
		 effective_config_json, speaker_snapshot_json, root_run_id, execution_depth, publish_mode,
		 commit_format_version, context_snapshot_json, created_at, started_at)
		VALUES (?, ?, ?, 'agent', ?, 1, 'running', '{}', ?, '{"kind":"host","displayName":"Host"}', ?, 0, 'private_to_parent', 2, '{}', ?, ?)`,
		runID, turnID, sessionID, messageID, string(anchorConfigJSON), runID, timestamp, timestamp); err != nil {
		return fmt.Errorf("create flow anchor run: %w", err)
	}
	return nil
}

// ForkFlowRun materializes a NEW meta-Run forked from a terminal source run. The
// completed transitive ancestors of the fork point (ancestors, by handle) are
// copied as checkpoints — never re-run — and every other node is seeded pending.
// The frozen plan (definition_json / config_digest / inputs_json) is reused
// verbatim; the source run is left read-only.
//
// Copy accounting (the audit chain the fork exists to preserve):
//   - child_run_id / child_run_ids_json / fan_out_instances are emptied: copying
//     the source's child ids would make the new run cancel the source's children
//     through nodeChildIDs and double-settle their usage. Lineage is derived from
//     forked_from_run_id + task_index, not stored on the node.
//   - total_tokens_used starts at 0: the new run counts only its own spend.
//   - an inherited acceptance_verdict is marked inherited:true so the run-level
//     summary never counts the parent's verdict as this run's judgment.
//
// ForkFlowRun creates the forked meta-Run. A non-empty idempotencyKey scopes the
// request to (source run, key): a retry returns the original fork (existing =
// true) instead of creating a second run, and a changed fromTask under the same
// key is a conflict. Keyless forks keep the "concurrent forks are independent"
// behavior.
// ForkTarget describes a fork onto a DIFFERENT published revision of the same
// Graph. Freeze is the target revision's frozen plan; Carry names the handles whose
// completed source checkpoint may be inherited, which the caller decides by
// comparing frozen execution identity (IdentityOfCheckpoint / IdentityOfFreeze).
// A handle absent from Carry is seeded pending and re-runs.
//
// The target's task set may differ from the source's: a task only in the source is
// dropped, a task only in the target starts pending, and task_index always comes
// from the target. That is why this path cannot reuse the source's node rows.
type ForkTarget struct {
	Freeze []FlowNodeFreeze
	Carry  map[string]bool
}

// ForkFlowRun forks onto the source run's own revision, verbatim. Kept as the
// original entry point so every existing caller and test is untouched.
func (r *AgentFlowRunRepo) ForkFlowRun(ctx context.Context, input CreateFlowRunInput,
	forkedFromRunID, forkedFromTask string, ancestors map[string]bool, idempotencyKey string) (*domain.RunAgentFlow, bool, error) {
	return r.ForkFlowRunOnto(ctx, input, forkedFromRunID, forkedFromTask, ancestors, idempotencyKey, nil)
}

func (r *AgentFlowRunRepo) ForkFlowRunOnto(ctx context.Context, input CreateFlowRunInput,
	forkedFromRunID, forkedFromTask string, ancestors map[string]bool, idempotencyKey string,
	onto *ForkTarget) (*domain.RunAgentFlow, bool, error) {
	if input.SessionID == "" || input.ProjectID == "" || input.FlowVersionID == "" {
		return nil, false, fmt.Errorf("session, project, and flow version are required")
	}
	if forkedFromRunID == "" || forkedFromTask == "" {
		return nil, false, fmt.Errorf("fork source run and task are required")
	}
	var def domain.FlowDefinition
	if len(input.DefinitionJSON) == 0 || json.Unmarshal(input.DefinitionJSON, &def) != nil {
		return nil, false, fmt.Errorf("flow definition snapshot is required")
	}
	if input.ConfigDigest == "" {
		return nil, false, fmt.Errorf("flow config digest is required")
	}
	manifestDigest, err := agentflow.ManifestDigest(input.ConfigDigest, input.InputsJSON)
	if err != nil {
		return nil, false, err
	}
	sourceNodes, err := r.ListNodes(ctx, forkedFromRunID)
	if err != nil {
		return nil, false, fmt.Errorf("read fork source nodes: %w", err)
	}
	// A fork onto another revision may add or drop tasks, so the source and target
	// task counts need not match; nodes are matched by handle instead.
	if onto == nil && len(sourceNodes) != len(def.Tasks) {
		return nil, false, fmt.Errorf("fork source freeze mismatch: version declares %d tasks, source covers %d",
			len(def.Tasks), len(sourceNodes))
	}
	if idempotencyKey != "" {
		run, existing, keyErr := r.replayForkByKey(ctx, forkedFromRunID, forkedFromTask, input.FlowVersionID, idempotencyKey)
		if keyErr != nil || existing {
			return run, existing, keyErr
		}
	}
	now := time.Now().UTC()
	timestamp := heroTime(now)
	runID := uuid.NewString()
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if err := createFlowAnchor(ctx, tx, input.SessionID, runID, &def, timestamp); err != nil {
		if idempotencyKey != "" && isUniqueViolation(err) {
			// A concurrent same-key fork committed its anchor first; the session's
			// one-active-top-run index rejects ours before the idempotency insert
			// runs. Roll back before re-reading (one connection per session DB).
			tx.Rollback()
			run, existing, keyErr := r.replayForkByKey(ctx, forkedFromRunID, forkedFromTask, input.FlowVersionID, idempotencyKey)
			if keyErr != nil {
				return nil, false, keyErr
			}
			if existing {
				return run, true, nil
			}
		}
		return nil, false, err
	}
	inputsJSON := input.InputsJSON
	if len(inputsJSON) == 0 {
		inputsJSON = json.RawMessage(`{}`)
	}
	var idempotencyKeyArg any
	if idempotencyKey != "" {
		idempotencyKeyArg = idempotencyKey
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO run_agent_flow
		(run_id, session_id, project_id, flow_version_id, manifest_digest, inputs_json, state,
		 total_tokens_used, created_at, updated_at, definition_json, config_digest,
		 forked_from_run_id, forked_from_task, idempotency_key)
		VALUES (?, ?, ?, ?, ?, ?, 'pending', 0, ?, ?, ?, ?, ?, ?, ?)`,
		runID, input.SessionID, input.ProjectID, input.FlowVersionID, manifestDigest,
		string(inputsJSON), timestamp, timestamp, string(input.DefinitionJSON), input.ConfigDigest,
		forkedFromRunID, forkedFromTask, idempotencyKeyArg); err != nil {
		if idempotencyKey != "" && isUniqueViolation(err) {
			// A concurrent request with the same key won the insert; the partial
			// unique index is the real dedup guard. Roll back before re-reading:
			// the session database serves one connection at a time.
			tx.Rollback()
			run, existing, keyErr := r.replayForkByKey(ctx, forkedFromRunID, forkedFromTask, input.FlowVersionID, idempotencyKey)
			if keyErr != nil {
				return nil, false, keyErr
			}
			if existing {
				return run, true, nil
			}
		}
		return nil, false, fmt.Errorf("create forked flow run: %w", err)
	}
	if onto == nil {
		for _, node := range sourceNodes {
			if err := insertForkedNode(ctx, tx, runID, node, ancestors[node.Handle], timestamp); err != nil {
				return nil, false, err
			}
		}
	} else {
		byHandle := make(map[string]*domain.RunAgentFlowNode, len(sourceNodes))
		for _, node := range sourceNodes {
			byHandle[node.Handle] = node
		}
		for _, frozen := range onto.Freeze {
			source := byHandle[frozen.Handle]
			// Carry only what the caller proved identical AND the source actually
			// completed AND the target's topology still treats as an ancestor.
			carry := onto.Carry[frozen.Handle] && source != nil &&
				source.TerminalState == domain.FlowNodeCompleted && ancestors[frozen.Handle]
			if err := insertForkedNodeFromFreeze(ctx, tx, runID, frozen, source, carry, timestamp); err != nil {
				return nil, false, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return &domain.RunAgentFlow{
		RunID: runID, SessionID: input.SessionID, ProjectID: input.ProjectID,
		FlowVersionID: input.FlowVersionID, ManifestDigest: manifestDigest,
		State: domain.FlowStatePending, InputsJSON: inputsJSON, CreatedAt: now, UpdatedAt: now,
		ForkedFromRunID: forkedFromRunID, ForkedFromTask: forkedFromTask, ForkReplayed: true,
	}, false, nil
}

// replayForkByKey resolves a fork Idempotency-Key against its source run. A hit
// with the same fromTask AND the same target revision returns the persisted run
// (its state may have advanced since creation); a hit with either different is a
// conflict, because the key belongs to the original request. Without the revision
// check, retrying one key against a newer revision would silently return a fork of
// the old one.
func (r *AgentFlowRunRepo) replayForkByKey(ctx context.Context, sourceRunID, fromTask, wantVersionID, key string) (*domain.RunAgentFlow, bool, error) {
	var existingID, existingTask, existingVersion string
	err := r.DB.QueryRowContext(ctx, `SELECT run_id, forked_from_task, flow_version_id FROM run_agent_flow
		WHERE forked_from_run_id=? AND idempotency_key=?`, sourceRunID, key).
		Scan(&existingID, &existingTask, &existingVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read fork idempotency key: %w", err)
	}
	if existingTask != fromTask || (wantVersionID != "" && existingVersion != wantVersionID) {
		return nil, false, domain.NewCodedError(domain.ErrorForkIdempotencyConflict,
			fmt.Errorf("idempotency key already forked run %s from task %q at revision %s",
				sourceRunID, existingTask, existingVersion))
	}
	run, err := r.GetRun(ctx, existingID)
	if err != nil {
		return nil, false, fmt.Errorf("read idempotent forked run: %w", err)
	}
	return run, true, nil
}

// insertForkedNode copies one source node into the forked run. A completed
// ancestor keeps its checkpoint (output + inherited verdict + finished_at); every
// other node is seeded pending with no checkpoint. Either way the child ids are
// emptied and attempts reset, so the fork never inherits the source's children or
// its spent retry budget.
func insertForkedNode(ctx context.Context, tx *sql.Tx, runID string, node *domain.RunAgentFlowNode,
	inheritedAncestor bool, timestamp string) error {
	skillsJSON, err := domain.EncodeFrozenSkills(node.FrozenSkills)
	if err != nil {
		return fmt.Errorf("fork node %d skills: %w", node.TaskIndex, err)
	}
	acceptanceJSON, _ := json.Marshal(node.Acceptance)
	if len(acceptanceJSON) == 0 || string(acceptanceJSON) == "null" {
		acceptanceJSON = json.RawMessage(`[]`)
	}
	budgetJSON := node.BudgetJSON
	if len(budgetJSON) == 0 {
		budgetJSON = json.RawMessage(`{}`)
	}
	writesJSON, _ := json.Marshal(node.Writes)
	heroDefJSON := node.HeroDefinitionJSON
	if len(heroDefJSON) == 0 {
		heroDefJSON = json.RawMessage(`{}`)
	}
	readOnly := 0
	if node.ReadOnly {
		readOnly = 1
	}
	optional := 0
	if node.Optional {
		optional = 1
	}
	state := "pending"
	var outputRef, verdict, finishedAt any
	verdict = ""
	if inheritedAncestor && node.TerminalState == domain.FlowNodeCompleted {
		state = "completed"
		if len(node.OutputRef) > 0 {
			outputRef = string(node.OutputRef)
		}
		if marked := markInheritedVerdict(node.AcceptanceVerdict); len(marked) > 0 {
			verdict = string(marked)
		}
		if node.FinishedAt != nil {
			finishedAt = heroTime(*node.FinishedAt)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO run_agent_flow_nodes
		(run_id, task_index, handle, hero_version_id, skill_digests_json, goal_digest, goal_text,
		 budget_json, acceptance_json, terminal_state, output_ref, acceptance_verdict,
		 created_at, finished_at, read_only, writes_json, hero_definition_json, optional, attempts,
		 child_run_id, child_run_ids_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, NULL, '[]')`,
		runID, node.TaskIndex, node.Handle, node.HeroVersionID, string(skillsJSON),
		node.GoalDigest, node.GoalText, string(budgetJSON), string(acceptanceJSON), state,
		outputRef, verdict, timestamp, finishedAt, readOnly, string(writesJSON), string(heroDefJSON),
		optional); err != nil {
		return fmt.Errorf("create forked node %d: %w", node.TaskIndex, err)
	}
	return nil
}

// insertForkedNodeFromFreeze writes one node of a fork onto another revision. The
// target's frozen plan supplies everything the task WILL run under; only a carried
// checkpoint's RESULT comes from the source. Projecting the freeze into a node and
// reusing insertForkedNode keeps one INSERT and one set of inheritance rules: the
// verdict is stamped inherited, child ids are emptied and attempts reset, exactly
// as a same-revision fork does.
func insertForkedNodeFromFreeze(ctx context.Context, tx *sql.Tx, runID string, frozen FlowNodeFreeze,
	source *domain.RunAgentFlowNode, carry bool, timestamp string) error {
	var acceptance []domain.FlowAcceptance
	if len(frozen.AcceptanceJSON) > 0 {
		if err := json.Unmarshal(frozen.AcceptanceJSON, &acceptance); err != nil {
			return fmt.Errorf("fork node %d acceptance: %w", frozen.TaskIndex, err)
		}
	}
	node := &domain.RunAgentFlowNode{
		TaskIndex: frozen.TaskIndex, Handle: frozen.Handle,
		HeroVersionID: frozen.HeroVersionID, FrozenSkills: frozen.Skills,
		GoalDigest: frozen.GoalDigest, GoalText: frozen.GoalText,
		BudgetJSON: frozen.BudgetJSON, Acceptance: acceptance,
		ReadOnly: frozen.ReadOnly, Optional: frozen.Optional,
		Writes: frozen.Writes, HeroDefinitionJSON: frozen.HeroDefinitionJSON,
		TerminalState: domain.FlowNodePending,
	}
	if carry {
		node.TerminalState = domain.FlowNodeCompleted
		node.OutputRef = source.OutputRef
		node.AcceptanceVerdict = source.AcceptanceVerdict
		node.FinishedAt = source.FinishedAt
	}
	return insertForkedNode(ctx, tx, runID, node, carry, timestamp)
}

// markInheritedVerdict stamps a copied acceptance verdict as inherited so the
// run-level summary excludes it (it is the parent run's judgment, not this run's).
// An absent or unreadable verdict is left alone: there is nothing to inherit.
func markInheritedVerdict(verdict json.RawMessage) json.RawMessage {
	if len(verdict) == 0 {
		return nil
	}
	var doc map[string]any
	if json.Unmarshal(verdict, &doc) != nil {
		return verdict
	}
	doc["inherited"] = true
	out, err := json.Marshal(doc)
	if err != nil {
		return verdict
	}
	return out
}

// InheritedNodeUsage derives the token spend of a forked run's copied ancestor
// checkpoints from the source run's child budget ledger. A fork clears its own
// child ids and starts total_tokens_used at 0 (it counts only its own spend), so
// the inherited amount is read from the parent at Inspector time and never
// stored. available is false when the source run or its nodes cannot be read
// (deleted / legacy), so the caller shows "inherited usage unavailable" rather
// than a misleading zero. A non-forked run returns available=false with no map.
func (r *AgentFlowRunRepo) InheritedNodeUsage(ctx context.Context, run *domain.RunAgentFlow) (map[string]int64, bool, error) {
	if run.ForkedFromRunID == "" {
		return nil, false, nil
	}
	if _, err := r.GetRun(ctx, run.ForkedFromRunID); err != nil {
		return nil, false, nil
	}
	parentNodes, err := r.ListNodes(ctx, run.ForkedFromRunID)
	if err != nil {
		return nil, false, nil
	}
	parentByHandle := make(map[string]*domain.RunAgentFlowNode, len(parentNodes))
	for _, node := range parentNodes {
		parentByHandle[node.Handle] = node
	}
	forkNodes, err := r.ListNodes(ctx, run.RunID)
	if err != nil {
		return nil, false, err
	}
	children := &OrchestratorChildren{DB: r.DB}
	usage := make(map[string]int64)
	for _, node := range forkNodes {
		if node.TerminalState != domain.FlowNodeCompleted {
			continue
		}
		parent := parentByHandle[node.Handle]
		if parent == nil {
			continue
		}
		var tokens int64
		for _, childID := range inheritedChildIDs(parent) {
			childUsage, err := children.ChildUsage(ctx, childID)
			if err != nil {
				return nil, false, err
			}
			tokens += childUsage.Tokens
		}
		if tokens > 0 {
			usage[node.Handle] = tokens
		}
	}
	return usage, true, nil
}

// inheritedChildIDs gathers the child Run ids recorded on a source node (the
// single hero child plus the fan_out set), deduplicated, mirroring the
// orchestrator's settlement gather so the inherited sum covers the same children.
func inheritedChildIDs(node *domain.RunAgentFlowNode) []string {
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	add(node.ChildRunID)
	for _, id := range node.ChildRunIDs {
		add(id)
	}
	return ids
}
