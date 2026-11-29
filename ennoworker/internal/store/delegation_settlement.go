package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// settleAttemptTx terminalizes the attempt row of a child Run (idempotent via
// the active-status guard) and settles the owning generation when the whole
// group is terminal. Generation settlement never selects by timestamp.
func settleAttemptTx(ctx context.Context, tx *sql.Tx, childRunID string, status domain.DelegationAttemptStatus,
	resultJSON json.RawMessage, terminalKind, errorCode, errorMessage string) error {
	var attemptID, groupID string
	var generation int
	if err := tx.QueryRowContext(ctx, `SELECT a.id,g.id,a.generation FROM delegation_item_attempts a
		JOIN delegation_items i ON i.id=a.item_id
		JOIN delegation_groups g ON g.id=i.group_id
		WHERE a.child_run_id=?`, childRunID).Scan(&attemptID, &groupID, &generation); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDelegationAttemptNotFound
		}
		return err
	}
	resultDigest := ""
	if len(resultJSON) > 0 {
		digest, err := digestJSON(json.RawMessage(resultJSON))
		if err != nil {
			return err
		}
		resultDigest = digest
	}
	usage := readChildUsageTx(ctx, tx, childRunID)
	usageJSON, err := json.Marshal(usage)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_item_attempts SET status=?,result_json=?,result_digest=?,
		terminal_kind=?,actual_usage_json=?,root_reconciled_at=?,finished_at=?,error_code=?,error_message=?
		WHERE id=? AND status IN ('queued','running')`,
		string(status), nullableBackfillJSON(string(resultJSON)), resultDigest, terminalKind,
		string(usageJSON), now, now, errorCode, errorMessage, attemptID); err != nil {
		return err
	}
	// Advance the dynamic task graph BEFORE the generation settlement check:
	// dependent tasks whose dependencies failed are marked blocked here so the
	// generation settlement below sees only terminal attempts; dependent tasks
	// whose dependencies all succeeded are reported ready for enqueue. Blocked
	// attempts never consume budget because their child Runs never start.
	if _, err := advanceDagTx(ctx, tx, groupID); err != nil {
		return err
	}
	// Settle the generation when every attempt of THIS generation is terminal.
	// Item substrate columns are frozen at generation 0 and must never gate
	// later generations. The first (and only) transition to settled creates the
	// logical completion and its durable delivery event in the same transaction.
	result, err := tx.ExecContext(ctx, `UPDATE delegation_group_generations SET status='settled',completed_at=?
		WHERE group_id=? AND generation=? AND status IN ('queued','running')
		  AND NOT EXISTS (SELECT 1 FROM delegation_item_attempts a JOIN delegation_items i ON i.id=a.item_id
			WHERE i.group_id=? AND a.generation=? AND a.status IN ('queued','running'))`,
		now, groupID, generation, groupID, generation)
	if err != nil {
		return err
	}
	if changed, _ := result.RowsAffected(); changed == 1 {
		if _, err := createCompletionTx(ctx, tx, groupID, generation); err != nil {
			return err
		}
	}
	return nil
}

// frozenReportContract is the report contract this completion must enforce, read
// from the delegation item that owns the child Run. nil means "nothing to
// enforce": either the Hero declared no contract, or the parent is an Agent Flow
// anchor, whose task verdict belongs to the agentflow fold (it needs the
// successful report to name the violation on the node, keep the output_ref, and
// drain the in-flight siblings before the flow fails). hero_meta_json is the same
// frozen Hero meta the child's effective config was built from, so the rule can
// never drift from the definition the child actually ran under. It reads through
// the caller's transaction because the session store runs SQLite with a single
// connection.
func frozenReportContract(ctx context.Context, tx *sql.Tx, childRunID, parentRunID string) (*domain.HeroReportContract, error) {
	var metaJSON sql.NullString
	var flowAnchor int
	err := tx.QueryRowContext(ctx, `SELECT i.hero_meta_json,
		EXISTS(SELECT 1 FROM run_agent_flow WHERE run_id=?)
		FROM delegation_item_attempts a JOIN delegation_items i ON i.id=a.item_id
		WHERE a.child_run_id=?`, parentRunID, childRunID).Scan(&metaJSON, &flowAnchor)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if flowAnchor == 1 || !metaJSON.Valid || strings.TrimSpace(metaJSON.String) == "" ||
		strings.TrimSpace(metaJSON.String) == "{}" {
		return nil, nil
	}
	var meta DelegationHeroMeta
	if err := json.Unmarshal([]byte(metaJSON.String), &meta); err != nil {
		// A frozen meta that cannot be decoded is a data error; returning nil here
		// would silently drop the contract it may declare.
		return nil, fmt.Errorf("decode frozen delegation Hero meta: %w", err)
	}
	return meta.Definition.ReportContract, nil
}

// FinalizeChildSuccess terminalizes a delegated_agent Run: it writes the
// complete private transcript to run_messages (no canonical message), folds the
// submit_result contract into the delegation item, settles the group when all
// items are terminal, and wakes the parent (waiting_children -> queued) so the
// Coordinator re-enqueues it. All in one transaction.
func (r *RunRepo) FinalizeChildSuccess(ctx context.Context, runID string, output domain.RunOutput) error {
	if output.Terminal == nil {
		return domain.NewCodedError(domain.ErrorIncompleteTerminalContract,
			errors.New("child Run finalize requires a submit_result contract"))
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var status, kind string
	var parent sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT status,run_kind,parent_run_id FROM agent_runs WHERE id=?`, runID).
		Scan(&status, &kind, &parent); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRunNotFound
		}
		return err
	}
	if kind != string(domain.RunKindDelegatedAgent) || !parent.Valid {
		return fmt.Errorf("%w: only delegated children can be child-finalized", ErrInvalidRunState)
	}
	if status == string(domain.RunSucceeded) {
		return nil // idempotent terminal replay
	}
	if domain.RunStatus(status).Terminal() {
		// Cancellation/failure won the race. Never append a success transcript or
		// emit success events for a terminal child.
		return nil
	}
	if status != string(domain.RunRunning) {
		return fmt.Errorf("%w: child must be running to finalize success", ErrInvalidRunState)
	}

	// A report that breaks the Hero's frozen contract is a failed completion, not a
	// success; see frozenReportContract for why a Graph task's child is left to the
	// fold instead.
	contract, err := frozenReportContract(ctx, tx, runID, parent.String)
	if err != nil {
		return err
	}
	if violation := domain.ValidateReportAgainstContract(output.Terminal, contract); violation != nil {
		_ = tx.Rollback() // release the connection the failure path needs
		_, _, err := r.FinalizeChildFailure(ctx, runID,
			string(domain.ErrorReportContractViolation), violation.Error())
		return err
	}

	timestamp := time.Now().UTC()
	if err := validateChildTerminalArtifactsTx(ctx, tx, runID, output.Terminal.ArtifactRefs); err != nil {
		return err
	}
	if _, _, err := AppendRunMessagesTx(ctx, tx, runID, domain.CommitFormatSpeakerV2, output.Messages, timestamp); err != nil {
		return err
	}
	finishedAt := timestamp.Format(time.RFC3339Nano)
	updated, err := tx.ExecContext(ctx, `UPDATE agent_runs SET status='succeeded', finished_at=?, error_code=NULL, error_message=NULL WHERE id=? AND status='running'`,
		finishedAt, runID)
	if err != nil {
		return err
	}
	if changed, _ := updated.RowsAffected(); changed != 1 {
		return fmt.Errorf("%w: child is no longer running", ErrInvalidRunState)
	}
	resultJSON, err := json.Marshal(output.Terminal)
	if err != nil {
		return err
	}
	// Locate the attempt and its generation. Retry children live only in the
	// attempt table; generation-0 children also own the substrate columns.
	var itemID, groupID string
	var generation int
	if err := tx.QueryRowContext(ctx, `SELECT i.id,i.group_id,a.generation FROM delegation_item_attempts a
		JOIN delegation_items i ON i.id=a.item_id
		WHERE a.child_run_id=?`, runID).Scan(&itemID, &groupID, &generation); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("child Run has no delegation attempt")
		}
		return err
	}
	if generation == 0 {
		// Generation 0 owns the folded item columns; later generations never
		// rewrite the frozen substrate.
		if _, err := tx.ExecContext(ctx, `UPDATE delegation_items SET status='succeeded', result_json=?
			WHERE id=? AND status IN ('pending','running')`, string(resultJSON), itemID); err != nil {
			return err
		}
	}
	// Terminalize the attempt state machine (idempotent) before settling. The
	// attempt status mirrors the submit_result contract so needs_input and
	// blocked attempts are addressable by the continuation commands.
	attemptStatus := domain.DelegationAttemptSucceeded
	switch output.Terminal.Status {
	case domain.SubmitBlocked:
		attemptStatus = domain.DelegationAttemptBlocked
	case domain.SubmitNeedsInput:
		attemptStatus = domain.DelegationAttemptNeedsInput
	}
	if err := settleAttemptTx(ctx, tx, runID, attemptStatus,
		resultJSON, string(output.Terminal.Status), "", ""); err != nil {
		return err
	}
	if attemptStatus == domain.DelegationAttemptNeedsInput {
		var sessionID, projectID string
		if err := tx.QueryRowContext(ctx, `SELECT ar.session_id,s.project_id FROM agent_runs ar
			JOIN sessions s ON s.id=ar.session_id WHERE ar.id=?`, runID).Scan(&sessionID, &projectID); err != nil {
			return err
		}
		if err := ProjectAttentionTx(ctx, tx, projectID, sessionID,
			domain.AttentionSourceDelegationItem, itemID, generation,
			domain.AttentionNeedsInput, true,
			needsInputDisplay(string(resultJSON), generation, output.Terminal.Blocker),
			&domain.AttentionAction{Kind: "delegation_input", ItemID: itemID,
				ExpectedGeneration: generation}); err != nil {
			return err
		}
	}
	// Fold the child's reservation back: release the reserved ceiling and
	// record actual usage exactly once (idempotent via root_reconciled_at).
	if err := reconcileRootBudgetTx(ctx, tx, runID); err != nil {
		return err
	}
	var remaining int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM delegation_items WHERE group_id=? AND status IN ('pending','running')`,
		groupID).Scan(&remaining); err != nil {
		return err
	}
	if generation == 0 && remaining == 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE delegation_groups SET status='settled' WHERE id=?`, groupID); err != nil {
			return err
		}
		// Wake the parent: waiting_children -> queued so the Coordinator
		// re-enqueues it with the folded tool result available.
		if _, err := tx.ExecContext(ctx, `UPDATE agent_runs SET status='queued', finished_at=NULL
			WHERE id=? AND status='waiting_children'`, parent.String); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE turns SET status='pending', updated_at=? WHERE id=(SELECT turn_id FROM agent_runs WHERE id=?)`,
			finishedAt, parent.String); err != nil {
			return err
		}

		// Inject folded child results into the parent's delegate_tasks tool call
		// result_preview so the parent resume sees real output instead of a placeholder.
		if err := injectFoldedResultsTx(ctx, tx, groupID, parent.String); err != nil {
			return err
		}
	}
	committedEvents, err := appendEventsTx(ctx, tx, runID,
		domain.PendingEvent{EventType: "run_transcript_committed", Payload: json.RawMessage(fmt.Sprintf(
			`{"count":%d,"format":2,"shadow":true}`, len(output.Messages)))},
		domain.PendingEvent{EventType: "child_result_folded", Payload: json.RawMessage(fmt.Sprintf(
			`{"status":"%s","summary":%q}`, output.Terminal.Status, output.Terminal.Summary))},
		domain.PendingEvent{EventType: "run_succeeded", Payload: json.RawMessage(`{"status":"succeeded"}`)},
	)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if r.Publisher != nil {
		r.Publisher.Publish(committedEvents...)
	}
	return nil
}

// FinalizeChildFailure atomically fails a delegated child, folds a bounded
// blocked result, settles its group, and queues the parent when every sibling
// is terminal. The returned wake flag is true only when this transaction moved
// the parent from waiting_children to queued.
func (r *RunRepo) FinalizeChildFailure(ctx context.Context, runID, code, message string) (string, bool, error) {
	if code == "" {
		code = string(domain.ErrorToolBatchFailed)
	}
	if len(message) > 4096 {
		message = message[:4096]
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()

	var status, kind string
	var parent sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT status,run_kind,parent_run_id FROM agent_runs WHERE id=?`, runID).
		Scan(&status, &kind, &parent); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, ErrRunNotFound
		}
		return "", false, err
	}
	if kind != string(domain.RunKindDelegatedAgent) || !parent.Valid {
		return "", false, fmt.Errorf("%w: only delegated children can be child-failed", ErrInvalidRunState)
	}
	if status == string(domain.RunFailed) {
		var parentStatus domain.RunStatus
		_ = tx.QueryRowContext(ctx, `SELECT status FROM agent_runs WHERE id=?`, parent.String).Scan(&parentStatus)
		return parent.String, parentStatus == domain.RunQueued, tx.Commit()
	}
	if domain.RunStatus(status).Terminal() {
		return parent.String, false, tx.Commit()
	}
	if status != string(domain.RunRunning) {
		return "", false, fmt.Errorf("%w: child must be running to finalize failure", ErrInvalidRunState)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	updated, err := tx.ExecContext(ctx, `UPDATE agent_runs SET status='failed',error_code=?,error_message=?,finished_at=?
		WHERE id=? AND status='running'`, code, message, now, runID)
	if err != nil {
		return "", false, err
	}
	if changed, _ := updated.RowsAffected(); changed != 1 {
		return "", false, fmt.Errorf("%w: child is no longer running", ErrInvalidRunState)
	}
	summary := "Delegated child failed: " + message
	if len(summary) > 4096 {
		summary = summary[:4096]
	}
	resultJSON, err := json.Marshal(domain.SubmitResult{Status: domain.SubmitBlocked,
		Summary: summary,
		Payload: json.RawMessage(fmt.Sprintf(`{"errorCode":%q}`, code))})
	if err != nil {
		return "", false, err
	}
	var itemID, groupID string
	var generation int
	if err := tx.QueryRowContext(ctx, `SELECT i.id,i.group_id,a.generation FROM delegation_item_attempts a
		JOIN delegation_items i ON i.id=a.item_id
		WHERE a.child_run_id=?`, runID).Scan(&itemID, &groupID, &generation); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, fmt.Errorf("child Run has no delegation attempt")
		}
		return "", false, err
	}
	if generation == 0 {
		itemUpdate, updateErr := tx.ExecContext(ctx, `UPDATE delegation_items SET status='failed',result_json=?
			WHERE id=? AND status IN ('pending','running')`, string(resultJSON), itemID)
		if updateErr != nil {
			return "", false, updateErr
		}
		if changed, _ := itemUpdate.RowsAffected(); changed != 1 {
			return "", false, fmt.Errorf("%w: child delegation item is already terminal", ErrDelegationConflict)
		}
	}
	// Terminalize the attempt state machine (idempotent) before settling.
	if err := settleAttemptTx(ctx, tx, runID, domain.DelegationAttemptFailed,
		resultJSON, string(domain.SubmitBlocked), code, message); err != nil {
		return "", false, err
	}
	// Fold the child's reservation back: release the reserved ceiling and
	// record actual usage exactly once (idempotent via root_reconciled_at).
	if err := reconcileRootBudgetTx(ctx, tx, runID); err != nil {
		return "", false, err
	}
	var remaining int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM delegation_items WHERE group_id=? AND status IN ('pending','running')`,
		groupID).Scan(&remaining); err != nil {
		return "", false, err
	}
	wakeParent := false
	if generation == 0 && remaining == 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE delegation_groups SET status='settled' WHERE id=? AND status='waiting_children'`, groupID); err != nil {
			return "", false, err
		}
		parentUpdate, err := tx.ExecContext(ctx, `UPDATE agent_runs SET status='queued',finished_at=NULL
			WHERE id=? AND status='waiting_children'`, parent.String)
		if err != nil {
			return "", false, err
		}
		parentChanged, _ := parentUpdate.RowsAffected()
		wakeParent = parentChanged == 1
		if wakeParent {
			if _, err := tx.ExecContext(ctx, `UPDATE turns SET status='pending',updated_at=?
				WHERE id=(SELECT turn_id FROM agent_runs WHERE id=?)`, now, parent.String); err != nil {
				return "", false, err
			}
			if err := injectFoldedResultsTx(ctx, tx, groupID, parent.String); err != nil {
				return "", false, err
			}
		}
	}
	payload, _ := json.Marshal(map[string]any{"status": "failed", "errorCode": code, "errorMessage": message})
	committed, err := appendEventsTx(ctx, tx, runID,
		domain.PendingEvent{EventType: "child_result_folded", Payload: resultJSON},
		domain.PendingEvent{EventType: "run_failed", Payload: payload})
	if err != nil {
		return "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	if r.Publisher != nil {
		r.Publisher.Publish(committed...)
	}
	return parent.String, wakeParent, nil
}

func validateChildTerminalArtifactsTx(ctx context.Context, tx *sql.Tx, runID string, refs []domain.ArtifactReference) error {
	seen := make(map[string]struct{}, len(refs))
	for _, reference := range refs {
		if reference.ArtifactID == "" || reference.Name == "" || reference.Kind == "" ||
			reference.MIMEType == "" || reference.SHA256 == "" {
			return fmt.Errorf("submit_result artifact reference is incomplete")
		}
		if _, exists := seen[reference.ArtifactID]; exists {
			return fmt.Errorf("artifact %s is referenced more than once", reference.ArtifactID)
		}
		seen[reference.ArtifactID] = struct{}{}
		var stored domain.ArtifactReference
		if err := tx.QueryRowContext(ctx, `SELECT id,name,kind,mime_type,size_bytes,sha256
			FROM artifacts WHERE id=? AND run_id=?`, reference.ArtifactID, runID).Scan(
			&stored.ArtifactID, &stored.Name, &stored.Kind, &stored.MIMEType, &stored.SizeBytes, &stored.SHA256); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("artifact %s was not produced by child Run", reference.ArtifactID)
			}
			return err
		}
		if stored.ArtifactID != reference.ArtifactID || stored.Name != reference.Name || stored.Kind != reference.Kind ||
			stored.MIMEType != reference.MIMEType || stored.SHA256 != reference.SHA256 ||
			(reference.SizeBytes != 0 && stored.SizeBytes != reference.SizeBytes) {
			return fmt.Errorf("artifact %s metadata does not match immutable storage", reference.ArtifactID)
		}
	}
	return nil
}

// injectFoldedResultsTx updates the parent's delegate_tasks tool_calls row with
// the folded results from all delegation items in the group. It runs inside the
// FinalizeChildSuccess transaction so the parent resume sees the real output.
func injectFoldedResultsTx(ctx context.Context, tx *sql.Tx, groupID, parentRunID string) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT di.name, di.result_json, di.status
		 FROM delegation_items di
		 WHERE di.group_id=? ORDER BY di.ordinal`, groupID)
	if err != nil {
		return err
	}
	defer rows.Close()
	type childResult struct {
		Name   string          `json:"name"`
		Status string          `json:"status"`
		Result json.RawMessage `json:"result"`
	}
	var children []childResult
	for rows.Next() {
		var name, status string
		var result sql.NullString
		if err := rows.Scan(&name, &result, &status); err != nil {
			return err
		}
		res := json.RawMessage("null")
		if result.Valid && result.String != "" {
			res = json.RawMessage(result.String)
		}
		children = append(children, childResult{Name: name, Status: status, Result: res})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	folded := map[string]any{"status": "settled", "children": children}
	foldedJSON, err := json.Marshal(folded)
	if err != nil {
		return err
	}

	// Find the delegate_tasks tool call for this parent run.
	var parentTCID string
	err = tx.QueryRowContext(ctx,
		`SELECT dg.parent_tool_call_id FROM delegation_groups dg WHERE dg.id=?`,
		groupID).Scan(&parentTCID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // No parent tool call to update.
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE tool_calls SET result_preview=? WHERE run_id=? AND tool_call_id=?`,
		string(foldedJSON), parentRunID, parentTCID); err != nil {
		return err
	}
	return nil
}

// needsInputDisplay is the Attention display payload of a needs_input item: the
// label facts plus the typed blocker the child reported.
//
// The blocker is copied as the typed value, never guessed: a result written
// before the field existed has no blocker, and its payload keeps exactly the
// keys it had (no `blocker` key at all). Fabricating one from the summary prose
// would be a plausible-looking lie, and the UI would label the row wrongly.
func needsInputDisplay(resultJSON string, generation int, blocker domain.SubmitBlocker) map[string]any {
	display := map[string]any{"kind": "needs_input", "generation": generation,
		"summary": boundedAttentionSummary(resultJSON)}
	if blocker != "" {
		display["blocker"] = string(blocker)
	}
	return display
}
