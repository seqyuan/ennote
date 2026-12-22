package main

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
)

// runEventRetentionWindow is how long a terminal, non-newest run's durable events
// survive before the startup pass may collect them. run_events is the replay
// substrate, not the canonical record: messages, checkpoints and the usage ledger
// live in their own tables and are never touched here. A client whose cursor
// predates what remains is told to resync (the events API's retained floor), so
// collecting old events can never silently drop a window the reader still needs.
const runEventRetentionWindow = 30 * 24 * time.Hour

// runEventGCResult reports one startup collection pass.
type runEventGCResult struct {
	RunsCollected int   // terminal, old, non-newest runs whose events were removed
	EventsRemoved int64 // run_events rows deleted
	RunsKept      int   // runs left alone (live, newest, recent, or eventless)
}

func (r runEventGCResult) describe() string {
	return fmt.Sprintf("runsCollected=%d eventsRemoved=%d runsKept=%d", r.RunsCollected, r.EventsRemoved, r.RunsKept)
}

// gcRunEvents collects the durable events of runs that can no longer be resumed
// from them: terminal, not the session's newest run, and quiet for the retention
// window. It runs once at startup, before recovery resumes any run, so the pass
// cannot interleave with an orchestrator appending to the same session.
//
// Two phases, mirroring gcStaleWorktrees' fail-closed gate: every session's run
// liveness is read FIRST, and any session that cannot be read aborts the whole
// pass with an error and no deletion. Acting on partial liveness knowledge is how
// a live run's events would be destroyed. Only then are the collected candidates
// deleted.
func gcRunEvents(ctx context.Context, sessions *sessionstore.Manager, projects *projectstore.Store,
	now time.Time, window time.Duration) (runEventGCResult, error) {
	var result runEventGCResult
	type candidate struct{ sessionID, runID string }
	var candidates []candidate

	projectList, err := projects.List(ctx)
	if err != nil {
		return result, err
	}
	for _, project := range projectList {
		for _, status := range []string{"active", "archived"} {
			sessionList, err := sessions.ListByProject(ctx, project.ID, status)
			if err != nil {
				return result, err
			}
			for _, session := range sessionList {
				db, err := sessions.OpenSession(ctx, session.ID)
				if err != nil {
					return result, fmt.Errorf("open session %s: %w", session.ID, err)
				}
				terminal, newest, err := sessionRunLiveness(ctx, db)
				if err != nil {
					return result, fmt.Errorf("read run states of %s: %w", session.ID, err)
				}
				for runID, isTerminal := range terminal {
					if !isTerminal || runID == newest {
						result.RunsKept++
						continue
					}
					var latest sql.NullString
					if err := db.QueryRowContext(ctx,
						`SELECT MAX(created_at) FROM run_events WHERE run_id=?`, runID).Scan(&latest); err != nil {
						return result, err
					}
					if !latest.Valid {
						result.RunsKept++ // no events: nothing to collect
						continue
					}
					quiet, err := time.Parse(time.RFC3339Nano, latest.String)
					if err != nil {
						return result, err
					}
					if now.Sub(quiet) < window {
						result.RunsKept++
						continue
					}
					candidates = append(candidates, candidate{session.ID, runID})
				}
			}
		}
	}

	for _, c := range candidates {
		db, err := sessions.OpenSession(ctx, c.sessionID)
		if err != nil {
			return result, err
		}
		res, err := db.ExecContext(ctx, `DELETE FROM run_events WHERE run_id=?`, c.runID)
		if err != nil {
			return result, err
		}
		removed, _ := res.RowsAffected()
		result.RunsCollected++
		result.EventsRemoved += removed
	}
	return result, nil
}

// sessionRunLiveness reads each run's terminal flag and the session's newest run
// (the last in created_at order). The newest run is never collected: it is the one
// a returning reader is most likely to resume from.
func sessionRunLiveness(ctx context.Context, db *sql.DB) (map[string]bool, string, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, status, created_at FROM agent_runs ORDER BY created_at, id`)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	terminal := map[string]bool{}
	newest := ""
	for rows.Next() {
		var id, status, createdAt string
		if err := rows.Scan(&id, &status, &createdAt); err != nil {
			return nil, "", err
		}
		terminal[id] = domain.RunStatus(status).Terminal()
		newest = id
	}
	return terminal, newest, rows.Err()
}
