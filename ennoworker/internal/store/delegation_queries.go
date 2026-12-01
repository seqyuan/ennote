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

func (r *DelegationRepo) GetGroup(ctx context.Context, groupID string) (*domain.DelegationGroup, error) {
	var group domain.DelegationGroup
	var createdAt string
	if err := r.DB.QueryRowContext(ctx, `SELECT id,parent_run_id,parent_tool_call_id,strategy,status,created_at
		FROM delegation_groups WHERE id=?`, groupID).Scan(&group.ID, &group.ParentRunID, &group.ParentToolCallID,
		&group.Strategy, &group.Status, &createdAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDelegationGroupNotFound
		}
		return nil, err
	}
	var err error
	group.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return nil, err
	}
	return &group, nil
}

// GroupForParentToolCall returns the group created for a parent tool call
// (idempotency key for re-dispatch after restart).
func (r *DelegationRepo) GroupForParentToolCall(ctx context.Context, parentRunID, parentToolCallID string) (*domain.DelegationGroup, error) {
	var group domain.DelegationGroup
	var createdAt string
	err := r.DB.QueryRowContext(ctx, `SELECT id,parent_run_id,parent_tool_call_id,strategy,status,created_at
		FROM delegation_groups WHERE parent_run_id=? AND parent_tool_call_id=?`, parentRunID, parentToolCallID).
		Scan(&group.ID, &group.ParentRunID, &group.ParentToolCallID, &group.Strategy, &group.Status, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrDelegationGroupNotFound
	}
	if err != nil {
		return nil, err
	}
	group.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return nil, err
	}
	return &group, nil
}

func (r *DelegationRepo) ListItems(ctx context.Context, groupID string) ([]domain.DelegationItem, error) {
	rows, err := r.DB.QueryContext(ctx, `SELECT id,group_id,child_run_id,name,hero_version_id,assignment_json,
		output_contract,budget_json,result_json,status,ordinal,depends_json,skills_json,created_at
		FROM delegation_items WHERE group_id=? ORDER BY ordinal`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDelegationItems(rows)
}

// TaskSkillsForChildRun returns the task-level additive preload Skill IDs
// frozen on the delegation item for this concrete attempt. Looking up through
// delegation_item_attempts keeps retry children attached to the same task
// contract without relying on the generation-zero child_run_id substrate.
func (r *DelegationRepo) TaskSkillsForChildRun(ctx context.Context, childRunID string) ([]string, error) {
	refs, err := r.TaskFrozenSkillsForChildRun(ctx, childRunID)
	if err != nil {
		return nil, err
	}
	if refs == nil {
		return nil, nil
	}
	return refs.IDs(), nil
}

// TaskFrozenSkillsForChildRun returns the task Skill refs including the content
// digests frozen on the delegation item. Legacy rows (bare ID arrays) decode to
// unpinned refs.
func (r *DelegationRepo) TaskFrozenSkillsForChildRun(ctx context.Context, childRunID string) (domain.FrozenSkillRefs, error) {
	var encoded string
	err := r.DB.QueryRowContext(ctx, `SELECT COALESCE(i.skills_json,'[]')
		FROM delegation_item_attempts a JOIN delegation_items i ON i.id=a.item_id
		WHERE a.child_run_id=?`, childRunID).Scan(&encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	refs, err := domain.DecodeFrozenSkills([]byte(encoded))
	if err != nil {
		return nil, fmt.Errorf("decode task skills for child run %s: %w", childRunID, err)
	}
	return refs, nil
}

// ListActivity returns stable parent-visible group and child state without
// exposing private child transcripts or execution configuration.
func (r *DelegationRepo) ListActivity(ctx context.Context, parentRunID string) (*domain.DelegationActivityPage, error) {
	if strings.TrimSpace(parentRunID) == "" {
		return nil, fmt.Errorf("parent run id is required")
	}
	// V2: the child's Hero identity comes from the frozen speaker snapshot
	// (or its HeroMeta), never from the removed global hero SQL tables.
	rows, err := r.DB.QueryContext(ctx, `SELECT
		g.id,g.parent_tool_call_id,g.strategy,g.status,g.created_at,
		i.id,COALESCE(i.child_run_id,''),i.name,i.status,COALESCE(i.result_json,''),i.created_at,
		'', '', COALESCE(ar.status,''),
		COALESCE(ar.speaker_snapshot_json,''),COALESCE(ar.error_code,''),COALESCE(ar.error_message,'')
		FROM delegation_groups g
		JOIN delegation_items i ON i.group_id=g.id
		LEFT JOIN agent_runs ar ON ar.id=i.child_run_id
		WHERE g.parent_run_id=?
		ORDER BY g.created_at,g.id,i.ordinal`, parentRunID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	page := &domain.DelegationActivityPage{ParentRunID: parentRunID, Groups: []domain.DelegationActivityGroup{}}
	groupIndexes := make(map[string]int)
	for rows.Next() {
		var groupID, parentToolCallID, groupCreatedAt string
		var strategy domain.DelegationStrategy
		var groupStatus domain.DelegationGroupStatus
		var child domain.DelegationChildActivity
		var itemCreatedAt, resultJSON, fallbackHandle, fallbackName, speakerJSON string
		if err := rows.Scan(&groupID, &parentToolCallID, &strategy, &groupStatus, &groupCreatedAt,
			&child.ItemID, &child.ChildRunID, &child.Name, &child.ItemStatus, &resultJSON, &itemCreatedAt,
			&fallbackHandle, &fallbackName, &child.RunStatus, &speakerJSON, &child.ErrorCode, &child.ErrorMessage); err != nil {
			return nil, err
		}
		child.HeroHandle, child.HeroDisplayName = fallbackHandle, fallbackName
		if child.ItemStatus == domain.DelegationItemBlocked && child.ErrorMessage == "" {
			// A blocked task never started: the terminal reason is always a
			// prerequisite task that failed, cancelled, or was itself blocked.
			// The exact dependency name is rendered from the task graph in the UI.
			child.ErrorCode = string(domain.ErrorDelegationDagInvalid)
			child.ErrorMessage = "Blocked: a prerequisite task did not complete"
		}
		if speakerJSON != "" && speakerJSON != "{}" {
			var speaker struct {
				Handle      string `json:"handle"`
				DisplayName string `json:"displayName"`
			}
			if err := json.Unmarshal([]byte(speakerJSON), &speaker); err != nil {
				return nil, fmt.Errorf("decode child speaker snapshot for %s: %w", child.ChildRunID, err)
			}
			if speaker.Handle != "" {
				child.HeroHandle = speaker.Handle
			}
			if speaker.DisplayName != "" {
				child.HeroDisplayName = speaker.DisplayName
			}
		}
		if resultJSON != "" {
			var result domain.SubmitResult
			if err := json.Unmarshal([]byte(resultJSON), &result); err != nil {
				return nil, fmt.Errorf("decode child terminal result for %s: %w", child.ItemID, err)
			}
			child.Result = &result
		}
		child.CreatedAt, err = time.Parse(time.RFC3339Nano, itemCreatedAt)
		if err != nil {
			return nil, err
		}

		groupIndex, ok := groupIndexes[groupID]
		if !ok {
			createdAt, parseErr := time.Parse(time.RFC3339Nano, groupCreatedAt)
			if parseErr != nil {
				return nil, parseErr
			}
			groupIndex = len(page.Groups)
			groupIndexes[groupID] = groupIndex
			page.Groups = append(page.Groups, domain.DelegationActivityGroup{
				ID: groupID, ParentToolCallID: parentToolCallID, Strategy: strategy,
				Status: groupStatus, Children: []domain.DelegationChildActivity{}, CreatedAt: createdAt,
			})
		}
		page.Groups[groupIndex].Children = append(page.Groups[groupIndex].Children, child)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return page, nil
}

func scanDelegationItems(rows *sql.Rows) ([]domain.DelegationItem, error) {
	items := make([]domain.DelegationItem, 0)
	for rows.Next() {
		var item domain.DelegationItem
		var childRun, assignment, budget, result, dependsJSON, skillsJSON sql.NullString
		var createdAt string
		if err := rows.Scan(&item.ID, &item.GroupID, &childRun, &item.Name, &item.HeroVersionID,
			&assignment, &item.OutputContract, &budget, &result, &item.Status, &item.Ordinal,
			&dependsJSON, &skillsJSON, &createdAt); err != nil {
			return nil, err
		}
		if childRun.Valid {
			item.ChildRunID = &childRun.String
		}
		item.AssignmentJSON = json.RawMessage(assignment.String)
		item.BudgetJSON = json.RawMessage(budget.String)
		if result.Valid {
			item.ResultJSON = json.RawMessage(result.String)
		}
		if dependsJSON.Valid && dependsJSON.String != "" && dependsJSON.String != "[]" {
			if err := json.Unmarshal([]byte(dependsJSON.String), &item.Depends); err != nil {
				return nil, fmt.Errorf("decode depends for item %s: %w", item.ID, err)
			}
		}
		if skillsJSON.Valid && skillsJSON.String != "" && skillsJSON.String != "[]" {
			ids, err := domain.SkillIDsFromJSON([]byte(skillsJSON.String))
			if err != nil {
				return nil, fmt.Errorf("decode skills for item %s: %w", item.ID, err)
			}
			item.Skills = ids
		}
		var err error
		item.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// AssignmentForChild returns the frozen task assignment of a child Run.
func (r *DelegationRepo) AssignmentForChild(ctx context.Context, childRunID string) (json.RawMessage, error) {
	var assignment string
	if err := r.DB.QueryRowContext(ctx, `SELECT i.assignment_json FROM delegation_item_attempts a
		JOIN delegation_items i ON i.id=a.item_id WHERE a.child_run_id=?`,
		childRunID).Scan(&assignment); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDelegationItemNotFound
		}
		return nil, err
	}
	return json.RawMessage(assignment), nil
}

// WorktreeForChild returns the isolated linked-worktree assignment frozen on a
// child Run's delegation item, or nil when the child runs in the shared
// canonical workspace. The executor reads it to swap the workspace root; a
// missing item is not an error here (the caller already loaded the assignment).
func (r *DelegationRepo) WorktreeForChild(ctx context.Context, childRunID string) (*domain.FlowWorktree, error) {
	var worktreeJSON string
	if err := r.DB.QueryRowContext(ctx, `SELECT i.worktree_json FROM delegation_item_attempts a
		JOIN delegation_items i ON i.id=a.item_id WHERE a.child_run_id=?`,
		childRunID).Scan(&worktreeJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if worktreeJSON == "" {
		return nil, nil
	}
	var worktree domain.FlowWorktree
	if err := json.Unmarshal([]byte(worktreeJSON), &worktree); err != nil {
		return nil, fmt.Errorf("decode worktree assignment for child %s: %w", childRunID, err)
	}
	return &worktree, nil
}

// ListOwnedChildren returns every non-terminal child Run of a parent.
func (r *DelegationRepo) ListOwnedChildren(ctx context.Context, parentRunID string) ([]domain.AgentRun, error) {
	rows, err := r.DB.QueryContext(ctx, runSelect+` WHERE parent_run_id=?
		AND status IN ('queued','running','waiting_for_approval') ORDER BY created_at`, parentRunID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := make([]domain.AgentRun, 0)
	for rows.Next() {
		run, err := scanAgentRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}
