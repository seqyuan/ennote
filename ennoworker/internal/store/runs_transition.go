package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// resolveRunApprovalAttentionTx clears the attention rows for every pending
// approval on a terminal Run. Questions share the approval source, so this
// covers both kinds.
func resolveRunApprovalAttentionTx(ctx context.Context, tx *sql.Tx, runID string) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT id FROM tool_approval_requests WHERE run_id=? AND status='pending'`, runID)
	if err != nil {
		return fmt.Errorf("list pending approvals: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := ResolveAttentionForSourceTx(ctx, tx, domain.AttentionSourceToolApproval, id, 0); err != nil {
			return fmt.Errorf("resolve approval attention: %w", err)
		}
	}
	return nil
}

func (r *RunRepo) transition(ctx context.Context, runID string, target domain.RunStatus, eventType string, errorCode, errorMessage *string) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	events, err := r.transitionTx(ctx, tx, runID, target, eventType, errorCode, errorMessage)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit run transition: %w", err)
	}
	if r.Publisher != nil && len(events) > 0 {
		r.Publisher.Publish(events...)
	}
	return nil
}

// transitionTx applies one Run status transition and its events inside the
// caller's transaction, returning the events that were appended. The caller owns
// commit and publication: Cancel settles children and the parent in one
// transaction, so the parent cannot terminalize separately from its children.
func (r *RunRepo) transitionTx(ctx context.Context, tx *sql.Tx, runID string, target domain.RunStatus, eventType string, errorCode, errorMessage *string) ([]domain.RunEvent, error) {
	current, turnID, err := loadRunStateTx(ctx, tx, runID)
	if err != nil {
		return nil, err
	}
	if current == target {
		return nil, nil
	}
	if !domain.CanTransitionRun(current, target) {
		return nil, fmt.Errorf("%w: %s -> %s", ErrInvalidRunState, current, target)
	}
	if target == domain.RunSucceeded {
		if err := requireNoOwnedChildrenTx(ctx, tx, runID); err != nil {
			return nil, fmt.Errorf("parent cannot succeed with owned children: %w", err)
		}
	}

	timestamp := time.Now().UTC().Format(time.RFC3339Nano)
	var callEvents []domain.PendingEvent
	if target.Terminal() {
		callEvents, err = applyTerminalTx(ctx, tx, runID, turnID, target, errorCode, errorMessage, timestamp)
	} else {
		err = writeRunStateTx(ctx, tx, runID, turnID, target, errorCode, errorMessage, timestamp)
	}
	if err != nil {
		return nil, err
	}
	statusEvent := runStatusEvent(eventType, target, errorCode, errorMessage)

	// Emit run_telemetry BEFORE the terminal event so SSE consumers always
	// receive the structured summary before the stream closes (§4.5).
	var pendingEvents []domain.PendingEvent
	if target.Terminal() {
		telemetry, telemetryErr := r.buildRunTelemetryTx(ctx, tx, runID, timestamp)
		if telemetryErr != nil {
			// Telemetry is best-effort: never block the terminal transition.
			telemetry = domain.RunTelemetryPayload{Partial: true}
		}
		telemetryPayload, _ := json.Marshal(telemetry)
		pendingEvents = append(callEvents,
			domain.PendingEvent{EventType: "run_telemetry", Payload: telemetryPayload},
			statusEvent)
	} else {
		pendingEvents = append(callEvents, statusEvent)
	}
	return appendEventsTx(ctx, tx, runID, pendingEvents...)
}

// loadRunStateTx reads the durable status and owning turn of a Run. Callers
// validate the requested transition against the returned status themselves so
// they can report the exact invalid edge.
func loadRunStateTx(ctx context.Context, tx *sql.Tx, runID string) (domain.RunStatus, sql.NullString, error) {
	var current domain.RunStatus
	var turnID sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT status, turn_id FROM agent_runs WHERE id = ?`, runID,
	).Scan(&current, &turnID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return current, turnID, ErrRunNotFound
		}
		return current, turnID, fmt.Errorf("load run state: %w", err)
	}
	return current, turnID, nil
}

// writeRunStateTx persists the Run status and mirrors it onto the owning turn.
func writeRunStateTx(ctx context.Context, tx *sql.Tx, runID string, turnID sql.NullString,
	target domain.RunStatus, errorCode, errorMessage *string, timestamp string) error {
	var startedAt, finishedAt any
	if target == domain.RunRunning {
		startedAt = timestamp
	}
	if target.Terminal() {
		finishedAt = timestamp
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE agent_runs
		 SET status = ?, started_at = COALESCE(?, started_at), finished_at = COALESCE(?, finished_at),
		     error_code = ?, error_message = ?
		 WHERE id = ?`,
		target, startedAt, finishedAt, errorCode, errorMessage, runID,
	); err != nil {
		return fmt.Errorf("update run state: %w", err)
	}
	if turnID.Valid {
		turnStatus := turnStatusForRun(target)
		if _, err := tx.ExecContext(ctx,
			`UPDATE turns SET status = ?, updated_at = ? WHERE id = ?`, turnStatus, timestamp, turnID.String,
		); err != nil {
			return fmt.Errorf("update turn state: %w", err)
		}
	}
	return nil
}

// applyTerminalTx is the single terminal path: it writes the terminal status
// and every side effect that must commit with it — active call and compaction
// closure, queued-input cancellation, approval and attention resolution, and
// checkpoint closure. It returns the events produced by those closures; the
// caller must append them (plus its own status event) with appendEventsTx
// inside the same transaction. Callers must hold tx and have already validated
// the transition.
func applyTerminalTx(ctx context.Context, tx *sql.Tx, runID string, turnID sql.NullString,
	target domain.RunStatus, errorCode, errorMessage *string, timestamp string) ([]domain.PendingEvent, error) {
	if !target.Terminal() {
		return nil, fmt.Errorf("%s is not a terminal run status", target)
	}
	if err := writeRunStateTx(ctx, tx, runID, turnID, target, errorCode, errorMessage, timestamp); err != nil {
		return nil, err
	}
	var callEvents []domain.PendingEvent
	if target == domain.RunSucceeded {
		var activeCalls int
		if err := tx.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM model_calls WHERE run_id = ? AND status = 'started') +
			(SELECT COUNT(*) FROM tool_calls WHERE run_id = ? AND status = 'started')`, runID, runID).Scan(&activeCalls); err != nil {
			return nil, fmt.Errorf("check active calls before success: %w", err)
		}
		if activeCalls != 0 {
			return nil, fmt.Errorf("successful run still has %d active calls", activeCalls)
		}
	} else {
		var err error
		callEvents, err = closeStartedCallsTx(ctx, tx, runID, target, errorCode, timestamp)
		if err != nil {
			return nil, err
		}
		compactionEvents, closeErr := closeActiveCompactionsTx(ctx, tx, runID, target, errorCode, errorMessage, timestamp)
		if closeErr != nil {
			return nil, closeErr
		}
		callEvents = append(callEvents, compactionEvents...)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE run_input_queue SET status = 'cancelled', cancelled_at = ?
		 WHERE run_id = ? AND status = 'queued'`, timestamp, runID,
	); err != nil {
		return nil, fmt.Errorf("cancel pending run inputs: %w", err)
	}
	if err := resolveRunApprovalAttentionTx(ctx, tx, runID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tool_approval_requests SET status='cancelled',resolved_at=?
		WHERE run_id=? AND status='pending'`, timestamp, runID); err != nil {
		return nil, fmt.Errorf("cancel pending approvals: %w", err)
	}
	checkpointStatus := domain.CheckpointInterrupted
	if target == domain.RunCancelled {
		checkpointStatus = domain.CheckpointCancelled
	}
	if _, err := tx.ExecContext(ctx, `UPDATE run_execution_checkpoints SET status=?,finished_at=?
		WHERE run_id=? AND status IN ('pending','executing')`, checkpointStatus, timestamp, runID); err != nil {
		return nil, fmt.Errorf("close execution checkpoints: %w", err)
	}
	return callEvents, nil
}

// runStatusEvent builds the run_events row announcing a Run status change.
func runStatusEvent(eventType string, target domain.RunStatus, errorCode, errorMessage *string) domain.PendingEvent {
	payload := map[string]any{"status": target}
	if errorCode != nil {
		payload["errorCode"] = *errorCode
	}
	if errorMessage != nil {
		payload["errorMessage"] = *errorMessage
	}
	encoded, _ := json.Marshal(payload)
	return domain.PendingEvent{EventType: eventType, Payload: encoded}
}

func closeActiveCompactionsTx(ctx context.Context, tx *sql.Tx, runID string, target domain.RunStatus,
	errorCode, errorMessage *string, timestamp string) ([]domain.PendingEvent, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM context_compactions WHERE run_id=? AND status IN ('planned','running')`, runID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	status := domain.CompactionFailed
	eventType := "context_compaction_failed"
	code := string(domain.ErrorCompactionProviderFailed)
	if errorCode != nil {
		code = *errorCode
	}
	if target == domain.RunCancelled || target == domain.RunInterrupted {
		status = domain.CompactionCancelled
		eventType = "context_compaction_cancelled"
		code = string(domain.ErrorCompactionCancelled)
	}
	message := "run terminated before context compaction completed"
	if errorMessage != nil {
		message = *errorMessage
	}
	var pending []domain.PendingEvent
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE context_compactions SET status=?,error_code=?,error_message=?,
			finished_at=? WHERE id=? AND status IN ('planned','running')`, status, code, message, timestamp, id); err != nil {
			return nil, err
		}
		payload, _ := json.Marshal(map[string]any{"compactionId": id, "errorCode": code})
		pending = append(pending, domain.PendingEvent{EventType: eventType, Payload: payload})
	}

	runRows, err := tx.QueryContext(ctx, `SELECT id FROM run_context_compactions
		WHERE run_id=? AND status IN ('planned','running')`, runID)
	if err != nil {
		return nil, err
	}
	var runIDs []string
	for runRows.Next() {
		var id string
		if err := runRows.Scan(&id); err != nil {
			runRows.Close()
			return nil, err
		}
		runIDs = append(runIDs, id)
	}
	if err := runRows.Close(); err != nil {
		return nil, err
	}
	runEventType := "run_context_compaction_failed"
	if status == domain.CompactionCancelled {
		runEventType = "run_context_compaction_cancelled"
	}
	for _, id := range runIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE run_context_compactions SET status=?,error_code=?,
			error_message=?,finished_at=? WHERE id=? AND status IN ('planned','running')`,
			status, code, message, timestamp, id); err != nil {
			return nil, err
		}
		payload, _ := json.Marshal(map[string]any{"compactionId": id, "scope": "run", "errorCode": code})
		pending = append(pending, domain.PendingEvent{EventType: runEventType, Payload: payload})
	}
	return pending, nil
}

func closeStartedCallsTx(ctx context.Context, tx *sql.Tx, runID string, target domain.RunStatus, errorCode *string, timestamp string) ([]domain.PendingEvent, error) {
	code := string(domain.ErrorToolBatchFailed)
	if errorCode != nil {
		code = *errorCode
	} else if target == domain.RunCancelled {
		code = string(domain.ErrorRunCancelled)
	} else if target == domain.RunInterrupted {
		code = "worker_restarted"
	}
	status := "failed"
	if target == domain.RunCancelled || target == domain.RunInterrupted {
		status = "cancelled"
	}

	type modelCall struct {
		id                 string
		iteration, attempt int
	}
	modelRows, err := tx.QueryContext(ctx, `SELECT id, iteration, attempt FROM model_calls
		WHERE run_id = ? AND status = 'started' ORDER BY seq`, runID)
	if err != nil {
		return nil, fmt.Errorf("list active model calls: %w", err)
	}
	var models []modelCall
	for modelRows.Next() {
		var call modelCall
		if err := modelRows.Scan(&call.id, &call.iteration, &call.attempt); err != nil {
			modelRows.Close()
			return nil, err
		}
		models = append(models, call)
	}
	if err := modelRows.Close(); err != nil {
		return nil, err
	}

	type toolCall struct {
		id, toolCallID, name string
		iteration, callIndex int
	}
	toolRows, err := tx.QueryContext(ctx, `SELECT id, tool_call_id, tool_name, iteration, call_index
		FROM tool_calls WHERE run_id = ? AND status = 'started' ORDER BY seq`, runID)
	if err != nil {
		return nil, fmt.Errorf("list active tool calls: %w", err)
	}
	var tools []toolCall
	for toolRows.Next() {
		var call toolCall
		if err := toolRows.Scan(&call.id, &call.toolCallID, &call.name, &call.iteration, &call.callIndex); err != nil {
			toolRows.Close()
			return nil, err
		}
		tools = append(tools, call)
	}
	if err := toolRows.Close(); err != nil {
		return nil, err
	}

	var pending []domain.PendingEvent
	for _, call := range models {
		if _, err := tx.ExecContext(ctx, `UPDATE model_calls SET status = ?, error_code = ?, finished_at = ?
			WHERE id = ? AND status = 'started'`, status, code, timestamp, call.id); err != nil {
			return nil, fmt.Errorf("close active model call: %w", err)
		}
		payload, _ := json.Marshal(map[string]any{"callId": call.id, "iteration": call.iteration,
			"attempt": call.attempt, "category": code, "retryable": false})
		pending = append(pending, domain.PendingEvent{EventType: "model_call_failed", Payload: payload})
	}
	for _, call := range tools {
		content := fmt.Sprintf("Tool call ended because the run became %s.", target)
		rawArtifacts, err := loadRawToolArtifactsTx(ctx, tx, runID, call.toolCallID)
		if err != nil {
			return nil, err
		}
		encodedArtifacts, _ := json.Marshal(nonNilArtifactReferences(rawArtifacts))
		if _, err := tx.ExecContext(ctx, `UPDATE tool_calls SET status = ?, result_preview = ?,
			raw_artifact_refs_json = ?, is_error = 1, finished_at = ?
			WHERE id = ? AND status = 'started'`, status, content, string(encodedArtifacts), timestamp, call.id); err != nil {
			return nil, fmt.Errorf("close active tool call: %w", err)
		}
		payload, _ := json.Marshal(map[string]any{"recordId": call.id, "iteration": call.iteration,
			"callIndex": call.callIndex, "toolCallId": call.toolCallID, "toolName": call.name,
			"content": content, "isError": true})
		pending = append(pending, domain.PendingEvent{EventType: "tool_call_completed", Payload: payload})
	}
	return pending, nil
}

func loadRawToolArtifactsTx(ctx context.Context, tx *sql.Tx, runID, toolCallID string) ([]domain.ArtifactReference, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,name,kind,mime_type,size_bytes,sha256,metadata_json
		FROM artifacts WHERE run_id=? AND source_tool_call_id=? ORDER BY created_at,id`, runID, toolCallID)
	if err != nil {
		return nil, fmt.Errorf("load raw tool artifacts: %w", err)
	}
	defer rows.Close()
	var references []domain.ArtifactReference
	for rows.Next() {
		var reference domain.ArtifactReference
		var metadataJSON string
		if err := rows.Scan(&reference.ArtifactID, &reference.Name, &reference.Kind, &reference.MIMEType,
			&reference.SizeBytes, &reference.SHA256, &metadataJSON); err != nil {
			return nil, err
		}
		var dimensions struct {
			Width  int `json:"width"`
			Height int `json:"height"`
		}
		_ = json.Unmarshal([]byte(metadataJSON), &dimensions)
		reference.Width, reference.Height = dimensions.Width, dimensions.Height
		references = append(references, reference)
	}
	return references, rows.Err()
}
