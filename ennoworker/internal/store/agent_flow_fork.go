package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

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