package agentflow

// The publish-time worst-case spend estimate. Advisory, not a gate: see
// ValidationResult.Warnings.

import (
	"fmt"
	"math"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// warn builds an advisory finding. Same shape as fail, different channel: the
// caller appends it to Warnings, which Valid does not consult.
func (v *Validator) warn(code, message, field string) ValidationDiagnostic {
	return ValidationDiagnostic{Code: code, Message: message, Field: field}
}

// validateBudgetWorstCase estimates the most this flow could spend and warns when
// that exceeds its declared total budget.
//
// It is a WARNING because the estimate is a pessimistic upper bound — every task
// retrying to its limit, every fan_out at its maximum, every loop at its ceiling —
// and a graph that would never actually reach it must still publish.
//
// Why warn at all: the flow budget is checked after a child settles, not before
// dispatch, so a parallel batch can overshoot it while in flight. Each child is
// still hard-bounded per model call by its own ceiling (AdmitModelCall), so this is
// not about a runaway child; it is about a configuration whose declared total is
// smaller than the sum of the ceilings it authorises. That is a mistake worth
// seeing before pressing Run, not after the tokens are spent.
func (v *Validator) validateBudgetWorstCase(add func(ValidationDiagnostic), def *domain.FlowDefinition,
	heroes []heroAdmissionFacts) {
	if def.Budget.MaxTotalTokens <= 0 {
		return
	}
	// A task on a loop path runs once per round plus the round that exits the loop.
	// Several rules may cover one task; the largest bound is the one that applies.
	loopRounds := map[string]int64{}
	for _, rule := range def.Convergence {
		multiplier := int64(rule.MaxRounds) + 1
		for _, handle := range loopPathNodes(rule.From, rule.To, def) {
			if multiplier > loopRounds[handle] {
				loopRounds[handle] = multiplier
			}
		}
	}
	total := int64(0)
	for _, hero := range heroes {
		// Every Hero ceiling is at least 1: hero_ceiling_invalid blocks a publish
		// otherwise, and this estimate only runs on a graph with no blocking finding.
		ceiling := hero.definition.DelegationPolicy.BudgetCeiling.MaxTotalTokens
		if hero.taskBudgetTokens > 0 {
			ceiling = hero.taskBudgetTokens
		}
		attempts := int64(1)
		if task, ok := def.Tasks[hero.taskName]; ok && task.Retry != nil && task.Retry.Max > 0 {
			attempts += int64(task.Retry.Max)
		}
		instances := int64(hero.fanOutInstances)
		if instances < 1 {
			instances = 1
		}
		rounds := loopRounds[hero.taskName]
		if rounds < 1 {
			rounds = 1
		}
		total = saturatingAdd(total, saturatingMul(saturatingMul(ceiling, attempts), saturatingMul(instances, rounds)))
	}
	if total > def.Budget.MaxTotalTokens {
		add(v.warn("budget_worst_case_exceeds",
			fmt.Sprintf("worst-case spend %d tokens exceeds max_total_tokens %d: every task retrying to its limit, every fan_out at its maximum and every loop at its ceiling would overshoot. The flow budget is checked after a task settles, so a parallel batch can overshoot while in flight; lower a task ceiling, retry.max, fan_out.max or max_rounds, or raise the total.",
				total, def.Budget.MaxTotalTokens),
			"budget.max_total_tokens"))
	}
}

// saturatingMul and saturatingAdd keep the estimate from wrapping around. A
// wrapped product could read as a small number and silently pass the comparison,
// which is the opposite of what a worst-case bound is for.
func saturatingMul(a, b int64) int64 {
	if a == 0 || b == 0 {
		return 0
	}
	if a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
}

func saturatingAdd(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
