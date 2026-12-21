package agentflow

// Publish bounds for a flow's infra-hold declaration.

import (
	"fmt"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// validateInfraHoldBounds keeps a declared hold bounded. Either bound may be raised
// for an unattended flow — an overnight run, a workflow waiting on a billing top-up
// — but a hold is a delay, not a licence to wait forever: past the ceiling the
// condition is not transient, and the task should fail with its reason intact
// rather than hold indefinitely.
//
// Zero keeps the default for that field, so a flow can raise one bound without
// restating the other.
func validateInfraHoldBounds(add func(ValidationDiagnostic), def *domain.FlowDefinition) {
	if def.InfraHold == nil {
		return
	}
	if def.InfraHold.MaxCount < 0 || def.InfraHold.MaxCount > domain.MaxFlowInfraHoldCount {
		add(ValidationDiagnostic{
			Code: "infra_hold_count_invalid",
			Message: fmt.Sprintf("flow infra_hold.max_count must be 0..%d (0 keeps the default %d)",
				domain.MaxFlowInfraHoldCount, domain.DefaultFlowInfraHoldCount),
			Field: "infra_hold.max_count",
		})
	}
	maxMinutes := int(domain.MaxFlowInfraHoldWallClock / time.Minute)
	if def.InfraHold.MaxWallClockMinutes < 0 || def.InfraHold.MaxWallClockMinutes > maxMinutes {
		add(ValidationDiagnostic{
			Code: "infra_hold_wall_clock_invalid",
			Message: fmt.Sprintf("flow infra_hold.max_wall_clock_minutes must be 0..%d (0 keeps the default %d minutes)",
				maxMinutes, int(domain.DefaultFlowInfraHoldWallClock/time.Minute)),
			Field: "infra_hold.max_wall_clock_minutes",
		})
	}
}
