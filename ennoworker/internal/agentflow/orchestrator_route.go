package agentflow

// Conditional-edge (route) runtime: deterministic predicate evaluation over a
// producer's recorded payload, and selectRouteTarget (first match wins, else the
// fallback). The inactivity join and cascade skip are shared with check-gate
// routing in branch.go; this file owns only the route-specific selection.
//
// Route is pure data evaluation — no code execution. A regex predicate uses Go's
// RE2 engine (linear time, no catastrophic backtracking) bounded by a pattern
// ceiling enforced at publish and an input ceiling here.

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// maxRouteInputLen bounds the string a contains/regex predicate scans. RE2 is
// already linear, so this is a belt-and-suspenders ceiling on unbounded payloads;
// an over-long input simply does not match.
const maxRouteInputLen = 64 * 1024

// selectRouteTarget evaluates the route deterministically: the first entry whose
// predicate matches wins; if none match, the fallback entry (no when) is selected.
// It returns "" only for a route with no fallback, which publish refuses.
func selectRouteTarget(route []domain.FlowRouteEntry, nodes map[string]*domain.RunAgentFlowNode) string {
	fallback := ""
	for i := range route {
		entry := route[i]
		if entry.When == nil {
			fallback = strings.TrimSpace(entry.To)
			continue
		}
		if evalRouteWhen(entry.When, nodes) {
			return strings.TrimSpace(entry.To)
		}
	}
	return fallback
}

// evalRouteWhen reads Field from the producer's recorded payload and applies Op.
// A missing producer, payload, or field — or a type the op cannot compare — yields
// false, so evaluation falls through to the next entry or the fallback rather than
// failing the flow. The producer is upstream of the router (publish guarantees it),
// so its payload exists once the router has completed.
func evalRouteWhen(when *domain.FlowRouteWhen, nodes map[string]*domain.RunAgentFlowNode) bool {
	producer := nodes[when.Task]
	if producer == nil || producer.TerminalState != domain.FlowNodeCompleted || len(producer.OutputRef) == 0 {
		return false
	}
	var payload map[string]any
	if err := json.Unmarshal(producer.OutputRef, &payload); err != nil {
		return false
	}
	value, ok := payload[when.Field]
	if !ok {
		return false
	}
	switch when.Op {
	case domain.RouteOpEq:
		return routeValuesEqual(value, when.Value)
	case domain.RouteOpNeq:
		return !routeValuesEqual(value, when.Value)
	case domain.RouteOpContains:
		text, textOK := value.(string)
		sub, subOK := when.Value.(string)
		if !textOK || !subOK || len(text) > maxRouteInputLen {
			return false
		}
		return strings.Contains(text, sub)
	case domain.RouteOpRegex:
		text, textOK := value.(string)
		pattern, patternOK := when.Value.(string)
		if !textOK || !patternOK || len(pattern) > maxRoutePatternLen || len(text) > maxRouteInputLen {
			return false
		}
		matched, err := regexp.MatchString(pattern, text)
		return err == nil && matched
	case domain.RouteOpGt:
		left, lok := routeNumber(value)
		right, rok := routeNumber(when.Value)
		return lok && rok && left > right
	case domain.RouteOpLt:
		left, lok := routeNumber(value)
		right, rok := routeNumber(when.Value)
		return lok && rok && left < right
	}
	return false
}

// routeValuesEqual compares two JSON values by kind: strings and bools directly,
// numbers as float64 (YAML decodes integers as int, JSON as float64). Values of
// different kinds are never equal.
func routeValuesEqual(a, b any) bool {
	switch av := a.(type) {
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	}
	an, aok := routeNumber(a)
	bn, bok := routeNumber(b)
	return aok && bok && an == bn
}

// routeNumber coerces a JSON/YAML numeric value to float64. Non-numbers (and
// non-finite floats, which never compare meaningfully) report false.
func routeNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}
