package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// retrySelection splits the resolved item states into the attempts this
// generation reruns and the attempts it reuses frozen. Every selected item
// must exist and be retry-eligible.
func retrySelection(items []itemState, itemIDs []string) ([]domain.DelegationAttemptReference, []itemState, error) {
	selected := make(map[string]struct{}, len(itemIDs))
	for _, itemID := range itemIDs {
		if strings.TrimSpace(itemID) == "" {
			return nil, nil, fmt.Errorf("retry selection contains an empty item id")
		}
		selected[itemID] = struct{}{}
	}
	// v1.5: expand the selection with the transitive blocked descendants of the
	// explicitly selected items. A blocked descendant depends (directly or
	// transitively) on a selected item; it is retried automatically so the task
	// graph resumes when its dependency retry succeeds. Its new attempt is
	// enqueued only after the dependency attempt settles successfully (the DAG
	// readiness filter in the coordinator).
	autoSelected := blockedDescendants(items, selected)
	for itemID := range autoSelected {
		selected[itemID] = struct{}{}
	}
	reused := make([]domain.DelegationAttemptReference, 0, len(items))
	retryItems := make([]itemState, 0, len(selected))
	for index := range items {
		state := &items[index]
		_, isSelected := selected[state.item.ID]
		if !isSelected {
			reused = append(reused, domain.DelegationAttemptReference{
				ItemID: state.item.ID, AttemptID: state.attemptID,
				Generation: state.attemptGen, ChildRunID: state.attemptChild,
				ResultDigest: state.resultDigest,
			})
			continue
		}
		if _, wasAuto := autoSelected[state.item.ID]; wasAuto {
			// Blocked descendants are automatically retried without an explicit
			// user selection; their blocked attempt is the only valid source.
			if state.attemptStatus != domain.DelegationAttemptBlocked {
				return nil, nil, domain.NewCodedError(domain.ErrorDelegationRetryIneligible,
					fmt.Errorf("auto-selected descendant for item %s has status %s", state.item.ID, state.attemptStatus))
			}
			retryItems = append(retryItems, *state)
			continue
		}
		if !domain.AttemptRetryEligible(state.attemptStatus) {
			return nil, nil, domain.NewCodedError(domain.ErrorDelegationRetryIneligible,
				fmt.Errorf("attempt for item %s has status %s", state.item.ID, state.attemptStatus))
		}
		retryItems = append(retryItems, *state)
	}
	if len(retryItems) == 0 {
		return nil, nil, domain.NewCodedError(domain.ErrorDelegationRetryIneligible,
			errors.New("no selected item is retry-eligible"))
	}
	return reused, retryItems, nil
}

// retrySnapshots are the frozen authorization and budget facts a retry
// generation persists before any child Run is created.
type retrySnapshots struct {
	Authorization       []map[string]string
	AuthorizationDigest string
	BudgetJSON          []byte
	BudgetDigest        string
	ReusedJSON          []byte
	RetrySelection      []string
	RetrySelectionJSON  []byte
	ApprovalRequired    bool
}

// freezeRetrySnapshotsTx freezes authorization and budget snapshots for the
// new generation, applying budget overrides to the retry items in place. The
// Hero version is the frozen item version — a republished or archived Hero
// never replaces it, but a disabled identity fails closed. A budget increase
// requires a durable retry budget approval before any child Run is created.
func (r *DelegationRepo) freezeRetrySnapshotsTx(ctx context.Context, tx *sql.Tx, retryItems []itemState,
	reused []domain.DelegationAttemptReference, input domain.RetryDelegationInput) (retrySnapshots, error) {
	authSnapshot := make([]map[string]string, 0, len(retryItems))
	var budgetSum domain.BudgetCeilingJSON
	approvalRequired := false
	for index := range retryItems {
		state := &retryItems[index]
		effective := string(state.item.BudgetJSON)
		ceiling := domain.BudgetCeilingJSON{}
		if err := json.Unmarshal(state.item.BudgetJSON, &ceiling); err != nil {
			return retrySnapshots{}, err
		}
		if override, ok := input.BudgetOverrides[state.item.ID]; ok {
			if err := r.validateRetryHeroAndCeilingTx(ctx, tx, state.item.ID, override); err != nil {
				return retrySnapshots{}, err
			}
			if budgetIncreased(ceiling, override) {
				approvalRequired = true
			}
			ceiling = override
			effective = mustMarshalJSON(ceiling)
		} else {
			if err := r.validateRetryHeroAndCeilingTx(ctx, tx, state.item.ID, ceiling); err != nil {
				return retrySnapshots{}, err
			}
		}
		state.item.BudgetJSON = json.RawMessage(effective)
		budgetSum.MaxModelCalls += ceiling.MaxModelCalls
		budgetSum.MaxToolCalls += ceiling.MaxToolCalls
		budgetSum.MaxTotalTokens += ceiling.MaxTotalTokens
		budgetSum.MaxOutputTokens += ceiling.MaxOutputTokens
		budgetSum.MaxCostMicros += ceiling.MaxCostMicros
		authSnapshot = append(authSnapshot, map[string]string{
			"itemId": state.item.ID, "heroVersionId": state.item.HeroVersionID,
		})
	}
	for _, reference := range reused {
		authSnapshot = append(authSnapshot, map[string]string{
			"itemId": reference.ItemID, "heroVersionId": referenceAttemptHeroVersion(ctx, tx, reference.AttemptID),
		})
	}
	authDigest, err := digestJSON(authSnapshot)
	if err != nil {
		return retrySnapshots{}, err
	}
	budgetJSON, err := json.Marshal(budgetSum)
	if err != nil {
		return retrySnapshots{}, err
	}
	budgetDigest, err := digestJSON(budgetSum)
	if err != nil {
		return retrySnapshots{}, err
	}
	reusedJSON, err := json.Marshal(reused)
	if err != nil {
		return retrySnapshots{}, err
	}
	// The persisted selection is the full set actually rerun (explicit user
	// selection plus automatically expanded blocked descendants), so audit and
	// resume see exactly which attempts this generation materialized.
	retrySelection := make([]string, 0, len(retryItems))
	for index := range retryItems {
		retrySelection = append(retrySelection, retryItems[index].item.ID)
	}
	retrySelectionJSON, err := json.Marshal(retrySelection)
	if err != nil {
		return retrySnapshots{}, err
	}
	return retrySnapshots{
		Authorization: authSnapshot, AuthorizationDigest: authDigest,
		BudgetJSON: budgetJSON, BudgetDigest: budgetDigest, ReusedJSON: reusedJSON,
		RetrySelection: retrySelection, RetrySelectionJSON: retrySelectionJSON,
		ApprovalRequired: approvalRequired,
	}, nil
}
