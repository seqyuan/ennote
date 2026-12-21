package agentflow

// Infrastructure-failure hold: a provider rate-limit or credential failure is not
// a verdict about the task's product, so re-dispatching immediately either hits
// the same condition again (burning the retry budget for nothing) or keeps
// failing until the budget is spent. The orchestrator instead HOLDS the node: it
// stays pending but is not dispatchable until resume_at, and the delay does not
// spend a retry attempt. The hold is bounded (hold_count + wall-clock caps) so a
// node that keeps hitting the same failure fails with infra_hold_exhausted
// instead of holding forever. The delay reuses the existing poll loop and a
// durable resume_at column, not a second scheduling channel.

import (
	"context"
	"fmt"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// Infra hold kinds. rate_limited is a transient provider condition that clears
// on its own (back off and retry); auth_required needs the user to fix a
// credential, so it raises an actionable Attention item.
const (
	infraHoldRateLimited  = "rate_limited"
	infraHoldAuthRequired = "auth_required"
)

// Bounded-hold defaults. The count cap and the wall-clock cap are independent:
// either one exhausting fails the task. They are per-orchestrator fields so two
// orchestrators (and two parallel tests) never share one knob.
const (
	defaultMaxInfraHoldCount     = 8
	defaultMaxInfraHoldWallClock = 30 * time.Minute
)

// infraHoldKind maps a child Run's durable failure code (agent_runs.error_code)
// to the infra kind that may be held, or "" when the failure is not a delayable
// infrastructure condition.
//
// Only codes that name a transient provider condition are held. The ambiguous
// provider_unavailable bucket is deliberately NOT held: it also collapses
// product-side failures (configuration_invalid, context_overflow,
// malformed_response), and delaying those would hide a real problem behind a
// retry that can never succeed. credential_unavailable is held as auth_required
// because the modelErrorCode mapping now preserves it precisely.
func infraHoldKind(code string) string {
	switch domain.ErrorCode(code) {
	case domain.ErrorProviderRateLimited, domain.ErrorProviderTimeout:
		return infraHoldRateLimited
	case domain.ErrorProviderAuthentication, domain.ErrorProviderCredentialUnavailable:
		return infraHoldAuthRequired
	default:
		return ""
	}
}

// holdInfraFailure classifies a failed child's durable error code and, when it
// names a delayable infrastructure condition, holds the node. It reports whether
// it handled the failure (so the caller skips the ordinary retry/fail path).
func (o *Orchestrator) holdInfraFailure(ctx context.Context, runID string, def *domain.FlowDefinition,
	node *domain.RunAgentFlowNode, childID string, total int64, remaining []inflightTask) bool {
	failureCode, _ := o.Children.ChildFailureCode(ctx, childID)
	kind := infraHoldKind(failureCode)
	if kind == "" {
		return false
	}
	o.holdTask(ctx, runID, def, node, kind, total, remaining)
	return true
}

// pollHeldFlow waits out one poll interval when a node is infrastructure-held,
// reporting whether it waited (the dispatch loop continues instead of failing a
// flow whose only remaining task is delayed). now is the dispatch loop's single
// per-tick clock reading — the same instant the ready set was computed against,
// so a resume_at that elapses mid-tick cannot make the node invisible to both
// checks at once. A cancelled caller context ends the wait; the loop top then
// terminalizes through the ordinary cancellation path.
func (o *Orchestrator) pollHeldFlow(ctx context.Context, nodes []*domain.RunAgentFlowNode, now time.Time) bool {
	if _, held := nextHoldResume(nodes, now); !held {
		return false
	}
	select {
	case <-ctx.Done():
	case <-time.After(o.PollInterval):
	}
	return true
}

// defaultInfraHoldKnobs defaults the bounded-hold caps for a directly constructed
// Orchestrator (Start calls it; a test may override either before Start).
func (o *Orchestrator) defaultInfraHoldKnobs() {
	if o.MaxInfraHoldCount <= 0 {
		o.MaxInfraHoldCount = defaultMaxInfraHoldCount
	}
	if o.MaxInfraHoldWallClock <= 0 {
		o.MaxInfraHoldWallClock = defaultMaxInfraHoldWallClock
	}
}

// infraHoldCapsKey carries one flow's declared hold bounds. One Orchestrator serves
// many runs concurrently, so a per-graph bound cannot live on its fields: it rides
// the run's context, exactly like the orchestrator epoch.
type infraHoldCapsKey struct{}

func withInfraHoldCaps(ctx context.Context, count int, wallClock time.Duration) context.Context {
	return context.WithValue(ctx, infraHoldCapsKey{}, [2]int64{int64(count), int64(wallClock)})
}

// infraHoldCountCap prefers the flow's declaration, then the orchestrator's field
// (a test may set it), then the default.
func (o *Orchestrator) infraHoldCountCap(ctx context.Context) int {
	if caps, ok := ctx.Value(infraHoldCapsKey{}).([2]int64); ok && caps[0] > 0 {
		return int(caps[0])
	}
	if o.MaxInfraHoldCount > 0 {
		return o.MaxInfraHoldCount
	}
	return defaultMaxInfraHoldCount
}

func (o *Orchestrator) infraHoldWallClockCap(ctx context.Context) time.Duration {
	if caps, ok := ctx.Value(infraHoldCapsKey{}).([2]int64); ok && caps[1] > 0 {
		return time.Duration(caps[1])
	}
	if o.MaxInfraHoldWallClock > 0 {
		return o.MaxInfraHoldWallClock
	}
	return defaultMaxInfraHoldWallClock
}

// infraHoldDelay is the backoff before the next dispatch of a held node.
// holdCount is the number of holds already taken (0 on the first), so the delay
// doubles per hold up to a kind-specific ceiling: a transient rate-limit backs
// off briefly, a credential failure (which needs a human) waits longer.
func infraHoldDelay(kind string, holdCount int) time.Duration {
	base, ceiling := 5*time.Second, 60*time.Second
	if kind == infraHoldAuthRequired {
		base, ceiling = 30*time.Second, 120*time.Second
	}
	delay := base
	for i := 0; i < holdCount; i++ {
		delay *= 2
		if delay >= ceiling {
			return ceiling
		}
	}
	return delay
}

// nextHoldResume returns the earliest future resume_at among the held
// (pending/interrupted) nodes, and whether any node is held. The dispatch loop
// uses it to wait out a delay instead of failing a flow that has no runnable task
// only because its next task is held.
func nextHoldResume(nodes []*domain.RunAgentFlowNode, now time.Time) (time.Time, bool) {
	var earliest time.Time
	found := false
	for _, node := range nodes {
		if node.ResumeAt == nil || !node.ResumeAt.After(now) {
			continue
		}
		if node.TerminalState != domain.FlowNodePending && node.TerminalState != domain.FlowNodeInterrupted {
			continue
		}
		if !found || node.ResumeAt.Before(earliest) {
			earliest = *node.ResumeAt
			found = true
		}
	}
	return earliest, found
}

// holdTask records one infrastructure hold of a failed attempt and decides what
// it does to the flow. The node is reset to pending in ONE CAS that clears the
// failure facts and writes the delay gate WITHOUT spending a retry attempt: the
// retry budget bounds product retries, the hold budget bounds infra delays, and
// the two are independent. A bounded-hold cap exhausting fails the task with
// infra_hold_exhausted (optional absorbs it), never an endless running node.
func (o *Orchestrator) holdTask(ctx context.Context, runID string, def *domain.FlowDefinition,
	node *domain.RunAgentFlowNode, kind string, total int64, remaining []inflightTask) {
	now := o.now()
	if node.HoldCount >= o.infraHoldCountCap(ctx) ||
		(node.HoldStartedAt != nil && now.Sub(*node.HoldStartedAt) > o.infraHoldWallClockCap(ctx)) {
		o.exhaustInfraHold(ctx, runID, node, total, remaining)
		return
	}
	// A cancelled flow is never held: the cancellation path is about to mark every
	// non-terminal node cancelled, so leave the node for it instead of writing a
	// delay the stop would override.
	if o.isCancelled(ctx, runID) {
		return
	}
	// One child per node at a time: a re-dispatch must not race a still-running
	// child of the same node. If a prior child has not settled, fall back to the
	// ordinary failure path rather than holding over a live child.
	if !o.nodeChildRunsSettled(ctx, node) {
		o.settleAttemptFailure(ctx, runID, def, node, "task_failed", total, remaining)
		return
	}
	resume := now.Add(infraHoldDelay(kind, node.HoldCount))
	count := node.HoldCount + 1
	started := node.HoldStartedAt
	if started == nil {
		first := now
		started = &first
	}
	err := o.Store.UpdateNode(ctx, runID, NodeUpdate{
		TaskIndex: node.TaskIndex, ExpectedStates: []domain.FlowNodeState{domain.FlowNodeRunning},
		SetState: domain.FlowNodePending, ClearErrorCode: true, ClearOutputRef: true,
		AcceptanceVerdict: clearedAcceptanceVerdict(),
		ResumeAt:          &resume, HoldReason: kind, HoldCount: &count, HoldStartedAt: started,
	})
	if err != nil {
		// A lost CAS (or any write failure) leaves the node with its failure fact:
		// the ordinary failure path decides next, never a guessed hold.
		o.settleAttemptFailure(ctx, runID, def, node, "task_failed", total, remaining)
		return
	}
	_ = o.Events.PublishFlow(ctx, runID, "flow_task_held", map[string]any{
		"flowRunId": runID, "task": node.Handle, "kind": kind,
		"resumeAt": resume.UTC().Format(time.RFC3339Nano), "holdCount": count,
	})
	o.raiseInfraHoldAttention(ctx, runID, node, kind, resume)
}

// exhaustInfraHold fails a task whose bounded hold budget is spent. It mirrors
// the ordinary failure tail (optional absorbs, otherwise the flow fails keeping
// its ledger) but with the named infra_hold_exhausted code and no retry: the
// delay budget, not the retry budget, is what ran out.
func (o *Orchestrator) exhaustInfraHold(ctx context.Context, runID string,
	node *domain.RunAgentFlowNode, total int64, remaining []inflightTask) {
	code := string(domain.ErrorInfraHoldExhausted)
	if !o.failTask(ctx, runID, node, code) {
		// The node write lost its CAS: another fold settled the node between this
		// decision and the write. The flow must follow that fold — ending it here
		// leaves the flow terminal while the node is still pending.
		return
	}
	if node.Optional {
		return
	}
	outcome := o.cancelInflight(ctx, runID, remaining)
	o.failKeepingUsage(ctx, runID, total, fmt.Sprintf("task %q %s", node.Handle, code)+outcome.reasonSuffix())
}

// holdAttention resolves the Attention items of held nodes once they settle. The
// hold marker (HoldReason) survives the terminal write, so "terminal + HoldReason"
// is a stable "this node was held" signal covering every terminal path (fold, fail,
// exhaust, cancel) without threading a seam through each writer. Interrupted is
// excluded: such a node re-dispatches and may hold again, so its item stays pending.
// resolved deduplicates across poll ticks; a nil seam disables resolution only.
type holdAttention struct {
	o        *Orchestrator
	resolved map[string]bool
}

func newHoldAttention(o *Orchestrator) *holdAttention {
	return &holdAttention{o: o, resolved: map[string]bool{}}
}

// reconcile resolves held nodes that have settled terminal in the latest checkpoint
// read. It runs each poll tick so an optional held node that settles early resolves
// once while the rest of the flow drains.
func (h *holdAttention) reconcile(ctx context.Context, runID string, nodes []*domain.RunAgentFlowNode) {
	if h.o.ResolveAttention == nil {
		return
	}
	for _, node := range nodes {
		if node.HoldReason == "" || h.resolved[node.Handle] {
			continue
		}
		switch node.TerminalState {
		case domain.FlowNodeCompleted, domain.FlowNodeFailed, domain.FlowNodeCancelled, domain.FlowNodeBlocked:
		default:
			continue
		}
		h.resolved[node.Handle] = true
		_ = h.o.ResolveAttention(ctx, runID, node.Handle)
	}
}

// atExit resolves from the final checkpoints when the loop exits (cancellation or a
// flow that became terminal this tick), before the per-tick reconcile can run again.
func (h *holdAttention) atExit(ctx context.Context, runID string) {
	if h.o.ResolveAttention == nil {
		return
	}
	if nodes, err := h.o.Store.ListNodes(ctx, runID); err == nil {
		h.reconcile(ctx, runID, nodes)
	}
}

// raiseInfraHoldAttention projects the hold into the Attention surface when the
// runtime wired one. auth_required is actionable (the user must fix a credential);
// rate_limited is informational. A nil seam disables the notification only — the
// hold itself is already durable.
func (o *Orchestrator) raiseInfraHoldAttention(ctx context.Context, runID string,
	node *domain.RunAgentFlowNode, kind string, resume time.Time) {
	if o.RaiseAttention == nil {
		return
	}
	flow, err := o.Store.GetRun(ctx, runID)
	if err != nil {
		return
	}
	reason := fmt.Sprintf("task %q held: %s (resume at %s)",
		node.Handle, kind, resume.UTC().Format(time.RFC3339Nano))
	_ = o.RaiseAttention(ctx, flow.ProjectID, flow.SessionID, runID, node.Handle, kind, reason,
		kind == infraHoldAuthRequired)
}
