package agentflow

// Conditional-edge (route) validation: the predicate vocabulary, target/fallback
// shape, and the producer-schema check that depends on A1's task outputs. Split
// out of validate.go so the generic publish checks and this vocabulary stay
// separately readable. Route is pure declarative data evaluation — no code path.

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// maxRoutePatternLen bounds a regex pattern (review M9). Go's regexp is RE2
// (linear time, no catastrophic backtracking), so this is a sanity ceiling on
// authoring size, not a ReDoS mitigation.
const maxRoutePatternLen = 512

func knownRouteOp(op string) bool {
	switch op {
	case domain.RouteOpEq, domain.RouteOpNeq, domain.RouteOpContains,
		domain.RouteOpRegex, domain.RouteOpGt, domain.RouteOpLt:
		return true
	}
	return false
}

// validateRoute enforces the conditional-edge contract: route hangs only on a
// running hero task; every target exists and is strictly downstream; exactly one
// fallback; predicates use a known op and a resolvable producer field.
func validateRoute(add func(ValidationDiagnostic), def *domain.FlowDefinition) {
	reach := reachabilityMatrix(def.Tasks, map[[2]string]int{})
	names := make([]string, 0, len(def.Tasks))
	for name := range def.Tasks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		task := def.Tasks[name]
		if len(task.Route) == 0 {
			continue
		}
		field := "tasks." + name
		// A check gate already branches through next{pass,fail} and a terminal
		// completes the flow with no downstream; neither carries a route. Same
		// shape as outputs_not_supported / acceptance_not_supported.
		if task.Type == domain.FlowTaskCheck || task.Terminal != nil {
			add(ValidationDiagnostic{Code: "route_not_supported",
				Message: fmt.Sprintf("task %q is a check or terminal task and cannot declare route", name),
				Field:   field + ".route"})
			continue
		}
		fallbacks := 0
		for i := range task.Route {
			entry := task.Route[i]
			entryField := fmt.Sprintf("%s.route[%d]", field, i)
			to := strings.TrimSpace(entry.To)
			if to == "" {
				add(ValidationDiagnostic{Code: "route_target_unknown",
					Message: fmt.Sprintf("task %q route entry %d references an unknown task", name, i),
					Field:   entryField + ".to"})
			} else if _, exists := def.Tasks[to]; !exists {
				add(ValidationDiagnostic{Code: "route_target_unknown",
					Message: fmt.Sprintf("task %q route entry %d references unknown task %q", name, i, to),
					Field:   entryField + ".to"})
			} else if to == name || !reach[name][to] {
				add(ValidationDiagnostic{Code: "route_target_not_downstream",
					Message: fmt.Sprintf("task %q route target %q is not downstream of the task", name, to),
					Field:   entryField + ".to"})
			}
			if entry.When == nil {
				fallbacks++
				continue
			}
			validateRouteWhen(add, def, reach, name, i, entry.When, entryField)
		}
		if fallbacks != 1 {
			add(ValidationDiagnostic{Code: "route_no_fallback",
				Message: fmt.Sprintf("task %q route must declare exactly one fallback entry (a route entry with no when); found %d", name, fallbacks),
				Field:   field + ".route"})
		}
	}
}

// validateRouteWhen checks one predicate: a known op, a compilable bounded regex
// pattern, and a producer field that resolves deterministically (the producer is
// the router or an upstream ancestor; the field is declared when the producer
// declares a schema, additive otherwise — mirroring goal_ref_unknown_field).
func validateRouteWhen(add func(ValidationDiagnostic), def *domain.FlowDefinition, reach map[string]map[string]bool,
	router string, index int, when *domain.FlowRouteWhen, entryField string) {
	whenField := entryField + ".when"
	if !knownRouteOp(when.Op) {
		add(ValidationDiagnostic{Code: "route_op_invalid",
			Message: fmt.Sprintf("task %q route entry %d uses unknown op %q (supported: eq, neq, contains, regex, gt, lt)", router, index, when.Op),
			Field:   whenField + ".op"})
	} else if when.Op == domain.RouteOpRegex {
		pattern, ok := when.Value.(string)
		if !ok {
			add(ValidationDiagnostic{Code: "route_op_invalid",
				Message: fmt.Sprintf("task %q route entry %d regex value must be a string pattern", router, index),
				Field:   whenField + ".value"})
		} else if len(pattern) > maxRoutePatternLen {
			add(ValidationDiagnostic{Code: "route_op_invalid",
				Message: fmt.Sprintf("task %q route entry %d regex pattern exceeds %d bytes", router, index, maxRoutePatternLen),
				Field:   whenField + ".value"})
		} else if _, err := regexp.Compile(pattern); err != nil {
			add(ValidationDiagnostic{Code: "route_op_invalid",
				Message: fmt.Sprintf("task %q route entry %d regex pattern is invalid: %v", router, index, err),
				Field:   whenField + ".value"})
		}
	}
	producer, exists := def.Tasks[when.Task]
	if when.Task == "" || !exists {
		add(ValidationDiagnostic{Code: "route_field_unknown",
			Message: fmt.Sprintf("task %q route entry %d references unknown producer task %q", router, index, when.Task),
			Field:   whenField + ".task"})
		return
	}
	if when.Task != router && !reach[when.Task][router] {
		add(ValidationDiagnostic{Code: "route_field_unknown",
			Message: fmt.Sprintf("task %q route entry %d producer %q is not upstream of the task, so its output cannot be resolved deterministically", router, index, when.Task),
			Field:   whenField + ".task"})
		return
	}
	if when.Field == "" {
		add(ValidationDiagnostic{Code: "route_field_unknown",
			Message: fmt.Sprintf("task %q route entry %d declares no field to read", router, index),
			Field:   whenField + ".field"})
		return
	}
	if len(producer.Outputs) > 0 {
		if _, declared := producer.Outputs[when.Field]; !declared {
			add(ValidationDiagnostic{Code: "route_field_unknown",
				Message: fmt.Sprintf("task %q route entry %d reads field %q but producer %q declares no output field %q", router, index, when.Field, when.Task, when.Field),
				Field:   whenField + ".field"})
		}
	}
}

// branchClaims collects every branch into a target handle as a branch claim, so
// branchConditions treats a check-gate target and a conditional-edge target alike:
// each target of one branching task demands a distinct decision on that task, which
// makes two branch-separated terminals mutually exclusive. It walks the same
// branchProjection the runtime uses, so the publish model and the run model enumerate
// targets from one source. Check decisions stay "pass"/"fail"; route decisions stay
// namespaced ("route:"+target) so the two never collide. The condition algebra is
// order-independent and sharedGateDecision sorts gates, so the single sorted walk
// preserves every diagnostic.
func branchClaims(def *domain.FlowDefinition) map[string][]branchClaim {
	names := make([]string, 0, len(def.Tasks))
	for name := range def.Tasks {
		names = append(names, name)
	}
	sort.Strings(names)
	claims := make(map[string][]branchClaim)
	for _, name := range names {
		for _, bt := range branchProjection(def.Tasks[name]) {
			if bt.target == name {
				continue
			}
			if _, ok := def.Tasks[bt.target]; !ok {
				continue
			}
			claims[bt.target] = append(claims[bt.target], branchClaim{gate: name, decision: bt.decision})
		}
	}
	return claims
}
