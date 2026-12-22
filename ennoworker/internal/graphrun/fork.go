package graphrun

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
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
func (s *Service) Fork(ctx context.Context, projectID, sessionID, runID, fromTask, toRevision, idempotencyKey string) (*domain.RunAgentFlow, error) {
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
	input := store.CreateFlowRunInput{
		SessionID: sessionID, ProjectID: projectID, FlowVersionID: snap.Run.FlowVersionID,
		DefinitionJSON: snap.DefinitionJSON, ConfigDigest: snap.ConfigDigest,
		InputsJSON: snap.Run.InputsJSON,
	}
	var onto *store.ForkTarget
	if toRevision != "" {
		input, onto, err = s.forkTarget(ctx, db, snap, fromTask, toRevision, input)
		if err != nil {
			return nil, err
		}
		def = domain.FlowDefinition{}
		if err := json.Unmarshal(input.DefinitionJSON, &def); err != nil {
			return nil, domain.NewCodedError(domain.ErrorForkRevisionUnreadable, err)
		}
	}
	if _, ok := def.Tasks[fromTask]; !ok {
		return nil, domain.NewCodedError(domain.ErrorForkTaskUnknown,
			fmt.Errorf("task %q is not in the frozen revision of run %s", fromTask, runID))
	}
	run, existing, err := repo.ForkFlowRunOnto(ctx, input, runID, fromTask,
		transitiveAncestors(&def, fromTask), idempotencyKey, onto)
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

// forkTarget resolves another published revision of the SAME Graph and decides
// which completed source checkpoints it may carry.
//
// Only a checkpoint whose frozen execution identity is unchanged is carried. The
// model binding lives inside the frozen Hero definition, so switching models
// changes the identity of every task using that Hero and those tasks re-run: this
// is partial continuation, not lossless model switching. Anything that cannot be
// proven identical re-runs, because carrying wrong provenance is not recoverable
// while re-running only costs tokens.
func (s *Service) forkTarget(ctx context.Context, db *sql.DB, snap *store.FlowRunSnapshot,
	fromTask, toRevision string, input store.CreateFlowRunInput) (store.CreateFlowRunInput, *store.ForkTarget, error) {
	graphID, _, ok := strings.Cut(snap.Run.FlowVersionID, "@")
	if !ok || graphID == "" {
		return input, nil, domain.NewCodedError(domain.ErrorForkRevisionUnreadable,
			fmt.Errorf("run %s has no graph revision to fork onto", snap.Run.RunID))
	}
	definition, heroes, revision, err := s.Sources.ReadGraphDefinitionRevision(graphID, toRevision)
	if err != nil {
		return input, nil, domain.NewCodedError(domain.ErrorForkRevisionUnreadable,
			fmt.Errorf("graph_legacy_revision: %w", err))
	}
	bundle, err := s.Sources.ReadGraphRevisionBundle(graphID, toRevision)
	if err != nil {
		return input, nil, err
	}
	// Inputs stay frozen: an ancestor's goal was resolved against them, which is the
	// same reason fork refuses vars/inputs overrides. The persisted payload is the
	// {inputs, vars} envelope, not a flat map.
	var frozen store.FlowDefinitionInputs
	if len(snap.Run.InputsJSON) > 0 {
		if err := json.Unmarshal(snap.Run.InputsJSON, &frozen); err != nil {
			return input, nil, domain.NewCodedError(domain.ErrorForkRevisionUnreadable, err)
		}
	}
	inputs := frozen.Inputs
	inputsJSON, err := store.NormalizeFlowInputs(definition, inputs, frozen.Vars)
	if err != nil {
		return input, nil, err
	}
	freeze, err := s.freezeDefinition(ctx, graphID, definition, heroes, bundle, inputs)
	if err != nil {
		return input, nil, err
	}
	definitionJSON, err := json.Marshal(definition)
	if err != nil {
		return input, nil, err
	}
	sourceNodes, err := (&store.AgentFlowRunRepo{DB: db}).ListNodes(ctx, snap.Run.RunID)
	if err != nil {
		return input, nil, err
	}
	ancestors := transitiveAncestors(definition, fromTask)
	carry := map[string]bool{}
	for _, frozen := range freeze {
		if !ancestors[frozen.Handle] {
			continue
		}
		var source *domain.RunAgentFlowNode
		for _, node := range sourceNodes {
			if node.Handle == frozen.Handle {
				source = node
				break
			}
		}
		if source == nil || source.TerminalState != domain.FlowNodeCompleted {
			continue
		}
		count := 0
		if task := definition.Tasks[frozen.Handle]; task.FanOut != nil {
			count, err = agentflow.FanOutInstanceCount(task, inputs, definition.Inputs[strings.TrimSpace(task.FanOut.Over)])
			if err != nil {
				return input, nil, fmt.Errorf("Task %q: %w", frozen.Handle, err)
			}
		}
		if store.IdentityOfCheckpoint(source).SameAs(store.IdentityOfFreeze(frozen, count)) {
			carry[frozen.Handle] = true
		}
	}
	input.FlowVersionID = FlowVersionID(graphID, revision.ID())
	input.DefinitionJSON = definitionJSON
	input.ConfigDigest = revision.Digest
	input.InputsJSON = inputsJSON
	return input, &store.ForkTarget{Freeze: freeze, Carry: carry}, nil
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
