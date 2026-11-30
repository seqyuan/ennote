package graphrun

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
)

// Fork creates a NEW meta-Run from a terminal source run's checkpoint, replaying
// from fromTask (inclusive). The completed transitive ancestors of fromTask are
// copied as checkpoints (never re-run); the rest replay. The frozen revision and
// inputs are reused verbatim — a fork is replay/what-if, not "change params and
// run" (that is a fresh Start of the same revision). The source run stays
// read-only, so the audit chain is never polluted, and the fork lands in the same
// Session (comparison is the primary use). vars/inputs overrides are deliberately
// not offered: an ancestor's goal was resolved against the old vars, so changing
// them while inheriting its completed state would break the very audit chain the
// fork exists to preserve.
//
// A non-empty idempotencyKey makes a retry return the original fork instead of
// creating a second run; the starter is not fired again for an existing run.
func (s *Service) Fork(ctx context.Context, projectID, sessionID, runID, fromTask, idempotencyKey string) (*domain.RunAgentFlow, error) {
	if s.Sessions == nil {
		return nil, fmt.Errorf("Graph runner is not configured")
	}
	session, err := s.Sessions.FindByID(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if session.ProjectID != projectID {
		return nil, fmt.Errorf("Session %s does not belong to Project %s", sessionID, projectID)
	}
	db, err := s.Sessions.OpenSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	repo := &store.AgentFlowRunRepo{DB: db}
	snap, err := repo.GetRunSnapshot(ctx, runID)
	if err != nil {
		return nil, domain.NewCodedError(domain.ErrorForkRevisionUnreadable, err)
	}
	if snap.Run.SessionID != sessionID || snap.Run.ProjectID != projectID {
		return nil, fmt.Errorf("flow run %s does not belong to Session %s", runID, sessionID)
	}
	if snap.Run.State != domain.FlowStateCompleted && snap.Run.State != domain.FlowStateFailed {
		return nil, domain.NewCodedError(domain.ErrorForkRunNotTerminal,
			fmt.Errorf("flow run %s is %s, not a terminal verdict", runID, snap.Run.State))
	}
	var def domain.FlowDefinition
	if err := json.Unmarshal(snap.DefinitionJSON, &def); err != nil {
		return nil, domain.NewCodedError(domain.ErrorForkRevisionUnreadable, err)
	}
	if _, ok := def.Tasks[fromTask]; !ok {
		return nil, domain.NewCodedError(domain.ErrorForkTaskUnknown,
			fmt.Errorf("task %q is not in the frozen revision of run %s", fromTask, runID))
	}
	run, existing, err := repo.ForkFlowRun(ctx, store.CreateFlowRunInput{
		SessionID: sessionID, ProjectID: projectID, FlowVersionID: snap.Run.FlowVersionID,
		DefinitionJSON: snap.DefinitionJSON, ConfigDigest: snap.ConfigDigest,
		InputsJSON: snap.Run.InputsJSON,
	}, runID, fromTask, transitiveAncestors(&def, fromTask), idempotencyKey)
	if err != nil {
		return nil, err
	}
	if existing {
		return run, nil
	}
	if s.OnRunStarted != nil {
		sessionPath, pathErr := s.Sessions.SessionPath(sessionID)
		if pathErr != nil {
			return nil, pathErr
		}
		if err := s.OnRunStarted(ctx, db, sessionPath, run.RunID); err != nil {
			return nil, err
		}
	}
	return run, nil
}

// transitiveAncestors returns the dependency closure of handle (excluding handle
// itself): every task that must have produced input before handle runs. A fork
// copies the completed members of this set as checkpoints and replays the rest.
func transitiveAncestors(def *domain.FlowDefinition, handle string) map[string]bool {
	ancestors := map[string]bool{}
	var visit func(string)
	visit = func(h string) {
		for _, dep := range def.Tasks[h].Depends {
			if ancestors[dep] {
				continue
			}
			ancestors[dep] = true
			visit(dep)
		}
	}
	visit(handle)
	return ancestors
}
