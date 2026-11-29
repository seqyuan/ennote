package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
)

// ensureRootDelegationBudgetTx lazily creates the root budget ledger row for
// the top-level root of a parent Run. It is idempotent and safe to call from
// every materialization path, including Runs that never froze an effective
// config snapshot (tests and legacy recovery paths).
func ensureRootDelegationBudgetTx(ctx context.Context, tx *sql.Tx, parentRunID string, policies *fileconfig.PolicyStore) error {
	var rootRunID string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(root_run_id,id) FROM agent_runs WHERE id=?`,
		parentRunID).Scan(&rootRunID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRunNotFound
		}
		return err
	}
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM delegation_root_budgets WHERE root_run_id=?`,
		rootRunID).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		return nil
	}
	// V2: the root budget ledger is frozen from the file-backed delegation
	// policy. The legacy global policy SQL path was removed.
	if policies == nil {
		return fmt.Errorf("delegation root budget requires a file-backed policy store")
	}
	_, err := freezeFileDelegationPolicyTx(ctx, tx, policies, rootRunID)
	return err
}

// reserveRootBudgetTx CAS-reserves one delegation group's total ceiling and
// concurrent-child count against the root ledger. The UPDATE only affects one
// row when every dimension stays within the frozen maximum, so concurrent
// groups contend on the same envelope and the loser creates nothing.
func reserveRootBudgetTx(ctx context.Context, tx *sql.Tx, parentRunID string, itemCount int, total domain.BudgetCeilingJSON) error {
	var rootRunID string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(root_run_id,id) FROM agent_runs WHERE id=?`,
		parentRunID).Scan(&rootRunID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRunNotFound
		}
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE delegation_root_budgets SET
		reserved_model_calls=reserved_model_calls+?,
		reserved_tool_calls=reserved_tool_calls+?,
		reserved_total_tokens=reserved_total_tokens+?,
		reserved_output_tokens=reserved_output_tokens+?,
		reserved_cost_usd_micros=reserved_cost_usd_micros+?,
		active_children=active_children+?,
		version=version+1,
		updated_at=?
		WHERE root_run_id=?
		  AND consumed_model_calls+reserved_model_calls+?<=max_model_calls
		  AND consumed_tool_calls+reserved_tool_calls+?<=max_tool_calls
		  AND consumed_total_tokens+reserved_total_tokens+?<=max_total_tokens
		  AND consumed_output_tokens+reserved_output_tokens+?<=max_output_tokens
		  AND (max_cost_usd_micros=0 OR consumed_cost_usd_micros+reserved_cost_usd_micros+?<=max_cost_usd_micros)
		  AND active_children+?<=max_concurrent_children`,
		total.MaxModelCalls, total.MaxToolCalls, total.MaxTotalTokens, total.MaxOutputTokens, total.MaxCostMicros,
		itemCount, now, rootRunID,
		total.MaxModelCalls, total.MaxToolCalls, total.MaxTotalTokens, total.MaxOutputTokens, total.MaxCostMicros,
		itemCount)
	if err != nil {
		return err
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return fmt.Errorf("%w: root budget cannot admit the requested delegation", ErrDelegationBudgetExceeded)
	}
	return nil
}

// reconcileRootBudgetTx releases one child's reservation and folds its actual
// usage into the root ledger at most once. The child's run_budgets row is the
// idempotency key: replaying reconciliation never double-charges.
func reconcileRootBudgetTx(ctx context.Context, tx *sql.Tx, childRunID string) error {
	var reconciled sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT root_reconciled_at FROM run_budgets WHERE run_id=?`,
		childRunID).Scan(&reconciled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil // no child budget row: nothing was reserved
		}
		return err
	}
	if reconciled.Valid {
		return nil
	}
	var rootRunID string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(root_run_id,parent_run_id) FROM agent_runs WHERE id=?`,
		childRunID).Scan(&rootRunID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRunNotFound
		}
		return err
	}
	var maxModel, maxTool, consumedModel, consumedTool int
	var maxTokens, maxOutput, maxCost, consumedTokens, consumedOutput, consumedCost int64
	if err := tx.QueryRowContext(ctx, `SELECT max_model_calls,max_tool_calls,max_total_tokens,max_output_tokens,max_cost_usd_micros,
		consumed_model_calls,consumed_tool_calls,consumed_tokens,consumed_output_tokens,consumed_cost_usd_micros
		FROM run_budgets WHERE run_id=?`, childRunID).Scan(
		&maxModel, &maxTool, &maxTokens, &maxOutput, &maxCost,
		&consumedModel, &consumedTool, &consumedTokens, &consumedOutput, &consumedCost); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE delegation_root_budgets SET
		reserved_model_calls=MAX(0,reserved_model_calls-?),
		reserved_tool_calls=MAX(0,reserved_tool_calls-?),
		reserved_total_tokens=MAX(0,reserved_total_tokens-?),
		reserved_output_tokens=MAX(0,reserved_output_tokens-?),
		reserved_cost_usd_micros=MAX(0,reserved_cost_usd_micros-?),
		consumed_model_calls=consumed_model_calls+?,
		consumed_tool_calls=consumed_tool_calls+?,
		consumed_total_tokens=consumed_total_tokens+?,
		consumed_output_tokens=consumed_output_tokens+?,
		consumed_cost_usd_micros=consumed_cost_usd_micros+?,
		active_children=MAX(0,active_children-1),
		version=version+1,
		updated_at=?
		WHERE root_run_id=?`,
		maxModel, maxTool, maxTokens, maxOutput, maxCost,
		consumedModel, consumedTool, consumedTokens, consumedOutput, consumedCost,
		now, rootRunID)
	if err != nil {
		return err
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return fmt.Errorf("root budget ledger is missing for %s", rootRunID)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE run_budgets SET root_reconciled_at=? WHERE run_id=? AND root_reconciled_at IS NULL`,
		now, childRunID); err != nil {
		return err
	}
	return nil
}

// ReserveChildBudget creates the child run_budgets ledger row exactly once (CAS
// via the primary key) from the item's frozen ceiling.
func (r *DelegationRepo) ReserveChildBudget(ctx context.Context, childRunID, itemID string) (*domain.RunBudget, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var budgetJSON string
	if err := tx.QueryRowContext(ctx, `SELECT budget_json FROM delegation_items WHERE id=?`, itemID).
		Scan(&budgetJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDelegationItemNotFound
		}
		return nil, err
	}
	var ceiling domain.BudgetCeilingJSON
	if err := json.Unmarshal([]byte(budgetJSON), &ceiling); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `INSERT INTO run_budgets
		(run_id,max_model_calls,max_tool_calls,max_total_tokens,max_output_tokens,max_cost_usd_micros,max_wall_time_ms,consumed_model_calls,consumed_tool_calls,consumed_tokens,reserved_at)
		VALUES(?,?,?,?,?,?,?,0,0,0,?)`,
		childRunID, ceiling.MaxModelCalls, ceiling.MaxToolCalls, ceiling.MaxTotalTokens,
		ceiling.MaxOutputTokens, ceiling.MaxCostMicros, ceiling.MaxWallTimeMS, now); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrDelegationBudgetReserved
		}
		return nil, fmt.Errorf("reserve child budget: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &domain.RunBudget{RunID: childRunID, MaxModelCalls: ceiling.MaxModelCalls,
		MaxToolCalls: ceiling.MaxToolCalls, MaxTotalTokens: ceiling.MaxTotalTokens,
		MaxOutputTokens: ceiling.MaxOutputTokens, MaxCostUSDMicros: ceiling.MaxCostMicros,
		MaxWallTimeMS: ceiling.MaxWallTimeMS, ReservedAt: time.Now().UTC()}, nil
}

// BeginBudget starts (or resumes) the wall clock and returns the remaining hard
// duration. The first child execution, not queue creation, starts wall time.
func (r *DelegationRepo) BeginBudget(ctx context.Context, runID string) (time.Duration, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var maxWall int64
	var started sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT max_wall_time_ms,started_at FROM run_budgets WHERE run_id=?`, runID).
		Scan(&maxWall, &started); err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	if !started.Valid {
		started.String, started.Valid = now.Format(time.RFC3339Nano), true
		if _, err := tx.ExecContext(ctx, `UPDATE run_budgets SET started_at=? WHERE run_id=? AND started_at IS NULL`,
			started.String, runID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if maxWall == 0 {
		return 0, nil
	}
	startedAt, err := time.Parse(time.RFC3339Nano, started.String)
	if err != nil {
		return 0, err
	}
	remaining := time.Duration(maxWall)*time.Millisecond - now.Sub(startedAt)
	if remaining <= 0 {
		return 0, ErrDelegationBudgetExceeded
	}
	return remaining, nil
}

func (r *DelegationRepo) AdmitModelCall(ctx context.Context, runID, modelProfileID string,
	estimatedInput int64, requestedMaxOutput int) (int, error) {
	if estimatedInput < 0 || requestedMaxOutput < 1 {
		return 0, ErrDelegationBudgetExceeded
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var maxModel int
	var maxTotal, maxOutput, maxCost, consumedTokens, consumedOutput, consumedCost int64
	var consumedModel int
	var maxWall, inputRate, outputRate int64
	var started sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT b.max_model_calls,b.max_total_tokens,b.max_output_tokens,
		b.max_cost_usd_micros,b.max_wall_time_ms,b.consumed_model_calls,b.consumed_tokens,
		b.consumed_output_tokens,b.consumed_cost_usd_micros,b.started_at
		FROM run_budgets b WHERE b.run_id=?`, runID).Scan(
		&maxModel, &maxTotal, &maxOutput, &maxCost, &maxWall, &consumedModel, &consumedTokens,
		&consumedOutput, &consumedCost, &started); err != nil {
		return 0, err
	}
	if r.Models != nil {
		model, err := r.Models.FindByID(ctx, modelProfileID)
		if err != nil || model == nil {
			if err == nil {
				err = fmt.Errorf("active model profile not found: %s", modelProfileID)
			}
			return 0, err
		}
		inputRate = model.InputCostUSDMicrosPerMillion
		outputRate = model.OutputCostUSDMicrosPerMillion
	} else {
		if err := tx.QueryRowContext(ctx, `SELECT input_cost_usd_micros_per_million,
			output_cost_usd_micros_per_million FROM model_profiles WHERE id=?`, modelProfileID).
			Scan(&inputRate, &outputRate); err != nil {
			return 0, err
		}
	}
	now := time.Now().UTC()
	if started.Valid && maxWall > 0 {
		startedAt, parseErr := time.Parse(time.RFC3339Nano, started.String)
		if parseErr != nil || now.Sub(startedAt) >= time.Duration(maxWall)*time.Millisecond {
			return 0, ErrDelegationBudgetExceeded
		}
	}
	if consumedModel+1 > maxModel || consumedTokens+estimatedInput >= maxTotal {
		return 0, ErrDelegationBudgetExceeded
	}
	allowed := int64(requestedMaxOutput)
	if remaining := maxTotal - consumedTokens - estimatedInput; allowed > remaining {
		allowed = remaining
	}
	if remaining := maxOutput - consumedOutput; allowed > remaining {
		allowed = remaining
	}
	if maxCost > 0 {
		if inputRate == 0 && outputRate == 0 {
			return 0, fmt.Errorf("%w: model pricing is unavailable", ErrDelegationBudgetExceeded)
		}
		inputCost := tokenCostMicros(estimatedInput, inputRate)
		remainingCost := maxCost - consumedCost - inputCost
		if remainingCost < 0 {
			return 0, ErrDelegationBudgetExceeded
		}
		if outputRate > 0 {
			affordable := remainingCost * 1_000_000 / outputRate
			if allowed > affordable {
				allowed = affordable
			}
		}
	}
	if allowed < 1 {
		return 0, ErrDelegationBudgetExceeded
	}
	startedValue := started.String
	if !started.Valid {
		startedValue = now.Format(time.RFC3339Nano)
	}
	updated, err := tx.ExecContext(ctx, `UPDATE run_budgets SET consumed_model_calls=consumed_model_calls+1,
		started_at=COALESCE(started_at,?) WHERE run_id=? AND consumed_model_calls=?`,
		startedValue, runID, consumedModel)
	if err != nil {
		return 0, err
	}
	if changed, _ := updated.RowsAffected(); changed != 1 {
		return 0, ErrDelegationBudgetExceeded
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int(allowed), nil
}

func (r *DelegationRepo) CompleteModelCall(ctx context.Context, runID, modelProfileID string, usage domain.Usage) error {
	var inputRate, outputRate int64
	if r.Models != nil {
		model, err := r.Models.FindByID(ctx, modelProfileID)
		if err != nil || model == nil {
			if err == nil {
				err = fmt.Errorf("active model profile not found: %s", modelProfileID)
			}
			return err
		}
		inputRate = model.InputCostUSDMicrosPerMillion
		outputRate = model.OutputCostUSDMicrosPerMillion
	} else {
		if err := r.DB.QueryRowContext(ctx, `SELECT input_cost_usd_micros_per_million,
			output_cost_usd_micros_per_million FROM model_profiles WHERE id=?`, modelProfileID).
			Scan(&inputRate, &outputRate); err != nil {
			return err
		}
	}
	totalInput := usage.InputTokens()
	tokens := totalInput + usage.OutputTokens
	cost := tokenCostMicros(totalInput, inputRate) + tokenCostMicros(usage.OutputTokens, outputRate)
	result, err := r.DB.ExecContext(ctx, `UPDATE run_budgets SET consumed_tokens=consumed_tokens+?,
		consumed_output_tokens=consumed_output_tokens+?,consumed_cost_usd_micros=consumed_cost_usd_micros+?
		WHERE run_id=? AND consumed_tokens+?<=max_total_tokens
		  AND consumed_output_tokens+?<=max_output_tokens
		  AND (max_cost_usd_micros=0 OR consumed_cost_usd_micros+?<=max_cost_usd_micros)`,
		tokens, usage.OutputTokens, cost, runID, tokens, usage.OutputTokens, cost)
	if err != nil {
		return err
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return ErrDelegationBudgetExceeded
	}
	return nil
}

func (r *DelegationRepo) AdmitToolCalls(ctx context.Context, runID string, count int) error {
	if count < 1 {
		return nil
	}
	now := time.Now().UTC()
	result, err := r.DB.ExecContext(ctx, `UPDATE run_budgets SET consumed_tool_calls=consumed_tool_calls+?,
		started_at=COALESCE(started_at,?) WHERE run_id=?
		  AND consumed_tool_calls+?<=max_tool_calls
		  AND (max_wall_time_ms=0 OR started_at IS NULL OR
			(julianday(?) - julianday(started_at))*86400000 < max_wall_time_ms)`,
		count, now.Format(time.RFC3339Nano), runID, count, now.Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return ErrDelegationBudgetExceeded
	}
	return nil
}

func tokenCostMicros(tokens, microsPerMillion int64) int64 {
	if tokens <= 0 || microsPerMillion <= 0 {
		return 0
	}
	whole, remainder := tokens/1_000_000, tokens%1_000_000
	if whole > math.MaxInt64/microsPerMillion {
		return math.MaxInt64
	}
	cost := whole * microsPerMillion
	if remainder > (math.MaxInt64-999_999)/microsPerMillion {
		return math.MaxInt64
	}
	partial := (remainder*microsPerMillion + 999_999) / 1_000_000
	if cost > math.MaxInt64-partial {
		return math.MaxInt64
	}
	return cost + partial
}

// RecordBudgetUsage remains for substrate callers that report an aggregate in
// one step. Runtime delegated execution uses the admission methods above.
func (r *DelegationRepo) RecordBudgetUsage(ctx context.Context, runID string, modelCalls, toolCalls int,
	tokens, outputTokens, costMicros int64) error {
	result, err := r.DB.ExecContext(ctx, `UPDATE run_budgets SET
		consumed_model_calls = consumed_model_calls + ?,
		consumed_tool_calls  = consumed_tool_calls + ?,
		consumed_tokens      = consumed_tokens + ?,
		consumed_output_tokens = consumed_output_tokens + ?,
		consumed_cost_usd_micros = consumed_cost_usd_micros + ?
		WHERE run_id = ?
		  AND consumed_model_calls + ? <= max_model_calls
		  AND consumed_tool_calls + ? <= max_tool_calls
		  AND consumed_tokens + ? <= max_total_tokens
		  AND consumed_output_tokens + ? <= max_output_tokens
		  AND (max_cost_usd_micros = 0 OR consumed_cost_usd_micros + ? <= max_cost_usd_micros)`,
		modelCalls, toolCalls, tokens, outputTokens, costMicros, runID,
		modelCalls, toolCalls, tokens, outputTokens, costMicros)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return ErrDelegationBudgetExceeded
	}
	return nil
}
