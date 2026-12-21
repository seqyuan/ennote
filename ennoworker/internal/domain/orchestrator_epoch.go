package domain

import "context"

// The orchestrator epoch is a write-authority token, not a domain fact: it names
// which orchestrator generation currently owns a meta-Run's state. It rides the
// context so the durable boundary can enforce it without threading a parameter
// through every checkpoint write, and it stays out of the API DTOs because no
// client reasons about it.
//
// Start takes a new number before launching a goroutine; a resume or a recovery
// takes another, which supersedes the previous owner. Every flow-level write then
// carries the number its orchestrator was launched with, so a superseded
// orchestrator's write matches no row rather than overwriting the live one's
// conclusion.

type orchestratorEpochKey struct{}

// WithOrchestratorEpoch returns ctx carrying the epoch its flow writes must match.
func WithOrchestratorEpoch(ctx context.Context, epoch int64) context.Context {
	return context.WithValue(ctx, orchestratorEpochKey{}, epoch)
}

// OrchestratorEpoch returns the epoch ctx carries and whether it carries one. A
// write with no epoch is not an orchestrator write — an API handler settling a
// run, a migration — and is not subject to the guard.
func OrchestratorEpoch(ctx context.Context) (int64, bool) {
	epoch, ok := ctx.Value(orchestratorEpochKey{}).(int64)
	return epoch, ok
}
