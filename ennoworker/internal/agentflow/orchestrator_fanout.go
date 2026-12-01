package agentflow

import (
	"context"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// waitChildren polls every child Run until all are terminal and honors the
// caller context.
//
// Flow cancellation is NOT handled here: it returns at once with the statuses it
// has read, and runFanOutTask hands the flow to cancelRemaining, which owns the
// stop -> cleanup -> publish sequence for the node's recorded children. A stop
// delivered here as well would write nothing, but it would make the cancel path
// observe already-settled children and report a stop it did not deliver - the
// payload has to name what this flow actually did.
func (o *Orchestrator) waitChildren(ctx context.Context, runID string, childIDs []string) (
	map[string]*domain.SubmitResult, map[string]domain.RunStatus) {
	results := map[string]*domain.SubmitResult{}
	statuses := map[string]domain.RunStatus{}
	pending := make(map[string]bool, len(childIDs))
	for _, id := range childIDs {
		pending[id] = true
	}
	ticker := time.NewTicker(o.PollInterval)
	defer ticker.Stop()
	for len(pending) > 0 {
		select {
		case <-ctx.Done():
			for id := range pending {
				statuses[id] = domain.RunInterrupted
			}
			return results, statuses
		case <-ticker.C:
		}
		for id := range pending {
			status, err := o.Children.ChildRunStatus(ctx, id)
			if err != nil {
				statuses[id] = domain.RunInterrupted
				delete(pending, id)
				continue
			}
			if status.Terminal() {
				statuses[id] = status
				result, _ := o.Children.ChildTerminalResult(ctx, id)
				if result != nil {
					results[id] = result
				}
				delete(pending, id)
				continue
			}
		}
		if o.isCancelled(ctx, runID) {
			// The stop belongs to cancelRemaining (see the comment above).
			return results, statuses
		}
	}
	return results, statuses
}
