package projection

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// SpentProjectionGrace is how long an applied projection outbox row (and its dedup
// ledger entry) is kept before the startup pass may collect it. The grace covers a
// crash between the projection commit and the projected_at mark: such a row is
// still un-projected and will be re-drained, and the ledger is what makes that
// replay idempotent.
const SpentProjectionGrace = 24 * time.Hour

// CollectSpentProjectionEvents removes outbox rows whose projection already landed
// and the applied_projection_events entries that can no longer be replayed.
//
// The ledger must outlive any outbox row that could still replay its event: a row
// whose projection committed but whose projected_at never landed (a crash between
// the two) is re-drained on the next start, and without its ledger entry an
// additive usage fold would double-count. So a ledger row is collected only when
// its event is NOT among the session's un-projected outbox rows, however old it is.
//
// Any session that cannot be read aborts the pass with an error and no deletion,
// the same fail-closed gate as the run-event collector.
func (r *Rebuilder) CollectSpentProjectionEvents(ctx context.Context, now time.Time, grace time.Duration) (int64, error) {
	if r == nil || r.Stores == nil || r.Projects == nil || r.Sessions == nil {
		return 0, fmt.Errorf("projection rebuilder is incomplete")
	}
	cutoff := now.Add(-grace).Format(time.RFC3339Nano)
	var removed int64
	projects, err := r.Projects.List(ctx)
	if err != nil {
		return 0, err
	}
	for _, project := range projects {
		for _, status := range []string{"active", "archived"} {
			sessions, err := r.Sessions.ListByProject(ctx, project.ID, status)
			if err != nil {
				return 0, err
			}
			for _, session := range sessions {
				n, err := r.collectSessionSpent(ctx, session.ID, cutoff)
				if err != nil {
					return removed, err
				}
				removed += n
			}
		}
	}
	return removed, nil
}

func (r *Rebuilder) collectSessionSpent(ctx context.Context, sessionID, cutoff string) (int64, error) {
	db, err := r.Sessions.OpenSession(ctx, sessionID)
	if err != nil {
		return 0, fmt.Errorf("open session %s: %w", sessionID, err)
	}
	rows, err := db.QueryContext(ctx, `SELECT event_id FROM projection_outbox WHERE projected_at IS NULL`)
	if err != nil {
		return 0, err
	}
	var pending []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		pending = append(pending, id)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}

	res, err := db.ExecContext(ctx,
		`DELETE FROM projection_outbox WHERE projected_at IS NOT NULL AND projected_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	removed, _ := res.RowsAffected()

	// The ledger lives in both projection databases; prune each with the same
	// exclusion so a replayable event keeps its dedup entry in both.
	exclude := ""
	args := []any{sessionID, cutoff}
	if len(pending) > 0 {
		placeholders := make([]string, len(pending))
		for i, id := range pending {
			placeholders[i] = "?"
			args = append(args, id)
		}
		exclude = " AND event_id NOT IN (" + strings.Join(placeholders, ",") + ")"
	}
	for _, ledger := range []*sql.DB{r.Stores.Catalog, r.Stores.Usage} {
		if _, err := ledger.ExecContext(ctx,
			`DELETE FROM applied_projection_events WHERE session_id=? AND applied_at < ?`+exclude, args...); err != nil {
			return removed, err
		}
	}
	return removed, nil
}
