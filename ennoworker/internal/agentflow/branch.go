package agentflow

// The unified branch substrate. A check gate's next{pass,fail} and a hero task's
// route are one branch model here: branchProjection enumerates a branching task's
// candidate targets (with the decision label each demands), and that single
// projection feeds both the publish-time claim algebra (branchClaims) and the
// runtime inactivity join (branchMismatchedTarget). selectBranchTarget dispatches
// on task type — a check reads its own command verdict, a route evaluates its
// predicates — but the cascade skip that keeps unselected branches out of the
// ready set is shared. The authoring surfaces (next YAML, route YAML) and the
// normalized definition are untouched, so existing revision digests are stable.

import (
	"encoding/json"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// branchTarget is one candidate target of a branching task and the decision label
// it demands on that task. Check gates use "pass"/"fail"; conditional edges use
// "route:"+target so the two never collide in the condition algebra.
type branchTarget struct {
	target   string
	decision string
}

// branchProjection enumerates a branching task's candidate targets. A check gate
// projects its next{pass,fail}; a hero task projects its route entries; a terminal
// or non-branching task projects nothing. Next on a hero task and route on a check
// task are inert (publish refuses route on check), so the projection dispatches on
// type exactly as the runtime evaluators it replaces did. Targets are trimmed and
// empties dropped; self-targets are kept here and filtered by the claim builder.
func branchProjection(task domain.FlowTask) []branchTarget {
	if task.Terminal != nil {
		return nil
	}
	if task.Type == domain.FlowTaskCheck {
		var out []branchTarget
		for _, decision := range []string{"pass", "fail"} {
			if target := strings.TrimSpace(task.Next[decision]); target != "" {
				out = append(out, branchTarget{target: target, decision: decision})
			}
		}
		return out
	}
	var out []branchTarget
	for i := range task.Route {
		if target := strings.TrimSpace(task.Route[i].To); target != "" {
			out = append(out, branchTarget{target: target, decision: "route:" + target})
		}
	}
	return out
}

// selectBranchTarget returns the target a resolved branching task selects. A check
// gate selects by its command verdict; a route selects by first matching predicate
// else fallback. node is the branching task's own completed node (the check verdict
// lives in its OutputRef); nodes resolves a route's upstream producers.
func selectBranchTarget(task domain.FlowTask, node *domain.RunAgentFlowNode,
	nodes map[string]*domain.RunAgentFlowNode) string {
	if task.Type == domain.FlowTaskCheck {
		if checkNodePass(node.OutputRef) {
			return strings.TrimSpace(task.Next["pass"])
		}
		return strings.TrimSpace(task.Next["fail"])
	}
	return selectRouteTarget(task.Route, nodes)
}

// branchMismatchedTarget reports whether handle is the target of a branch that is
// unresolved or does not select it. An uncompleted gate/router keeps every target
// inactive (a failed or optional-failed check selects no branch); a resolved one
// selects exactly one target, and every other target is inactive. The caller
// (inactiveBranch) cascades this through depends ancestors.
func branchMismatchedTarget(handle string, def *domain.FlowDefinition,
	nodes map[string]*domain.RunAgentFlowNode) bool {
	for name, task := range def.Tasks {
		if !projectsTarget(task, handle) {
			continue
		}
		node := nodes[name]
		if node == nil || node.TerminalState != domain.FlowNodeCompleted {
			return true // branch not yet resolved -> target inactive
		}
		if selectBranchTarget(task, node, nodes) != handle {
			return true // verdict/predicate selects another branch
		}
	}
	return false
}

// projectsTarget reports whether handle is one of the task's projected targets.
func projectsTarget(task domain.FlowTask, handle string) bool {
	for _, bt := range branchProjection(task) {
		if bt.target == handle {
			return true
		}
	}
	return false
}

// checkNodePass reads the deterministic pass verdict from a check checkpoint.
func checkNodePass(outputRef json.RawMessage) bool {
	if len(outputRef) == 0 {
		return false
	}
	var out struct {
		Pass bool `json:"pass"`
	}
	if err := json.Unmarshal(outputRef, &out); err != nil {
		return false
	}
	return out.Pass
}
