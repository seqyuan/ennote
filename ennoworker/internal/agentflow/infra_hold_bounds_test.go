package agentflow

import (
	"context"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A flow may raise its own hold bounds: an unattended Graph waiting on a billing
// top-up must not be judged dead after the attended-session default of 30 minutes.
// The declaration rides the run's context, so it must win over the orchestrator's
// own default — here the orchestrator is left at 8 and the flow declares 3.
func TestFlowInfraHoldDeclarationOverridesTheDefaultCap(t *testing.T) {
	def := fanOutDef(2)
	def.InfraHold = &domain.FlowInfraHold{MaxCount: 3}
	fake, err := newFakeStore(def)
	require.NoError(t, err)
	children := newFakeChildren()
	children.failHandles["scan-1"] = true
	children.failureCodes["scan-1"] = string(domain.ErrorProviderRateLimited)
	orch := newOrchestrator(fake, children, &fakeEvents{})
	// Deliberately NOT set: Start defaults it to 8. Only the declaration can produce 3.
	clock := &fakeClock{}
	orch.Now = clock.now
	stop := advanceUntilTerminal(fake, clock, time.Second)
	defer stop()

	orch.Start(context.Background(), "flow-run-1")
	require.Equal(t, domain.FlowStateFailed, waitTerminal(t, fake))

	node := nodesByHandle(t, fake)["scan"]
	assert.Equal(t, string(domain.ErrorInfraHoldExhausted), node.ErrorCode)
	assert.Equal(t, 3, node.HoldCount, "the flow's declaration must bound the hold, not the orchestrator default")
	assert.Equal(t, 4, children.dispatched("scan-1"), "initial dispatch + one per hold")
}

// Precedence: a flow's declaration wins, an unset field falls back to the
// orchestrator's own cap, and only then to the default. Injecting the defaults into
// the context would silently override a cap the orchestrator was constructed with.
func TestInfraHoldCapPrecedence(t *testing.T) {
	orch := &Orchestrator{MaxInfraHoldCount: 2, MaxInfraHoldWallClock: 24 * time.Hour}
	ctx := context.Background()

	assert.Equal(t, 2, orch.infraHoldCountCap(ctx), "no declaration: the orchestrator's cap applies")
	assert.Equal(t, 24*time.Hour, orch.infraHoldWallClockCap(ctx))

	declared := withInfraHoldCaps(ctx, 5, 0)
	assert.Equal(t, 5, orch.infraHoldCountCap(declared), "a declaration wins")
	assert.Equal(t, 24*time.Hour, orch.infraHoldWallClockCap(declared),
		"an unset declared field must not zero the orchestrator's cap")

	bare := &Orchestrator{}
	assert.Equal(t, defaultMaxInfraHoldCount, bare.infraHoldCountCap(ctx))
	assert.Equal(t, defaultMaxInfraHoldWallClock, bare.infraHoldWallClockCap(ctx))
}

func TestParseInfraHoldRoundTrip(t *testing.T) {
	def, err := ParseDefinition([]byte(`schemaVersion: 1
id: unattended
budget:
  max_total_tokens: 100000
infra_hold:
  max_count: 20
  max_wall_clock_minutes: 480
tasks:
  work:
    hero: writer@1
    goal: "do it"
`))
	require.NoError(t, err)
	require.NotNil(t, def.InfraHold)
	assert.Equal(t, 20, def.InfraHold.MaxCount)
	assert.Equal(t, 480, def.InfraHold.MaxWallClockMinutes)
}

func TestValidationBoundsInfraHold(t *testing.T) {
	for _, testCase := range []struct {
		name string
		hold domain.FlowInfraHold
		code string
	}{
		{"count too high", domain.FlowInfraHold{MaxCount: domain.MaxFlowInfraHoldCount + 1}, "infra_hold_count_invalid"},
		{"count negative", domain.FlowInfraHold{MaxCount: -1}, "infra_hold_count_invalid"},
		{"wall clock too high", domain.FlowInfraHold{MaxWallClockMinutes: int(domain.MaxFlowInfraHoldWallClock/time.Minute) + 1}, "infra_hold_wall_clock_invalid"},
		{"wall clock negative", domain.FlowInfraHold{MaxWallClockMinutes: -1}, "infra_hold_wall_clock_invalid"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			def := parseValid(t)
			def.InfraHold = &testCase.hold
			result := validator().Validate(context.Background(), def)
			assert.False(t, result.Valid)
			assert.Contains(t, codes(result), testCase.code)
		})
	}
}

func TestValidationAcceptsARaisedInfraHold(t *testing.T) {
	def := parseValid(t)
	def.InfraHold = &domain.FlowInfraHold{MaxCount: 20, MaxWallClockMinutes: 480}
	result := validator().Validate(context.Background(), def)
	assert.True(t, result.Valid, "%v", result.Diagnostics)
}
