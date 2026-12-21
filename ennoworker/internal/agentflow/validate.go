package agentflow

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// ValidationDiagnostic is one publish-time finding. It appears in Diagnostics
// when it blocks the publish, and in Warnings when it is advisory.
type ValidationDiagnostic struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
}

// ValidationResult is the fail-loud publish verdict.
type ValidationResult struct {
	Valid       bool                   `json:"valid"`
	Diagnostics []ValidationDiagnostic `json:"diagnostics"`
	// Warnings are advisory findings that do NOT block the publish. They exist for
	// estimates a graph can legitimately exceed in the worst case but rarely reaches
	// in practice: gating on those would refuse valid graphs, while saying nothing
	// would leave a misconfiguration invisible until it ran.
	Warnings     []ValidationDiagnostic `json:"warnings,omitempty"`
	ConfigDigest string                 `json:"configDigest,omitempty"`
}

// HeroInfo is the publish-time resolution of one hero@version reference.
type HeroInfo struct {
	VersionID  string
	Definition domain.HeroDefinition
}

// Resolver resolves external references at publish time. It is the seam the
// store wires with live SQL/catalog lookups; tests use a stub.
type Resolver interface {
	ResolveHero(ctx context.Context, heroRef string) (*HeroInfo, error)
	KnownSkill(ctx context.Context, name string) bool
	ToolReadOnly(ctx context.Context, tool string) bool
}

// Validator runs the full §5.3 publish validation (9 checks, fail loud).
type Validator struct {
	Resolver Resolver
	// CheckAllowlist is the sandbox executable allowlist for check tasks.
	CheckAllowlist []string
	// CheckAllowlistAllowsAll mirrors a policy mode that already permits every
	// executable (allow_existing_behavior). It is opt-in so an empty allowlist
	// still fails closed by default.
	CheckAllowlistAllowsAll bool
	// MaxFanOut bounds fan_out.max.
	MaxFanOut int
	// MaxRounds bounds convergence max_rounds.
	MaxRounds int
}

func (v *Validator) fail(code, message, field string) ValidationDiagnostic {
	return ValidationDiagnostic{Code: code, Message: message, Field: field}
}

func (v *Validator) allowedCheckExec(command string) bool {
	if v.CheckAllowlistAllowsAll {
		return true
	}
	if v.CheckAllowlist == nil {
		return false
	}
	first := strings.Fields(command)
	if len(first) == 0 {
		return false
	}
	exec := first[0]
	for _, allowed := range v.CheckAllowlist {
		if exec == allowed {
			return true
		}
	}
	return false
}

// Validate runs all checks against a parsed definition. Resolver is required:
// nil fails closed (hero/skill/read-only checks cannot run).
func (v *Validator) Validate(ctx context.Context, def *domain.FlowDefinition) *ValidationResult {
	result := &ValidationResult{}
	add := func(d ValidationDiagnostic) {
		result.Diagnostics = append(result.Diagnostics, d)
	}
	addWarning := func(d ValidationDiagnostic) {
		result.Warnings = append(result.Warnings, d)
	}
	if def == nil {
		result.Diagnostics = append(result.Diagnostics, v.fail("definition_required", "flow definition is required", ""))
		result.Valid = false
		return result
	}
	if v.Resolver == nil {
		result.Diagnostics = append(result.Diagnostics,
			v.fail("resolver_unavailable", "publish validation requires a resolver", ""))
		result.Valid = false
		return result
	}

	// contextFrom is canonical context metadata, not an edge. Normalizing it up
	// front keeps every later check (and the digest at the end) independent of
	// the order an in-memory caller built the list in.
	normalizeContextRefs(def)

	// 1. schemaVersion strictly parsed.
	if def.SchemaVersion != domain.FlowSchemaVersion {
		add(v.fail("schema_version_unsupported",
			fmt.Sprintf("flow schemaVersion must be %d", domain.FlowSchemaVersion), "schemaVersion"))
	}

	// 2. Exactly one entry task (in-degree 0 == 1). In-degree counts the
	// task's own depends (prerequisites): the entry is the task with no
	// depends at all. `contextFrom` is NOT counted here: a context subscription
	// is not a prerequisite, so it must never change the entry-task count or
	// the ready set (see snapshotSources in context_mode.go).
	indegree := make(map[string]int, len(def.Tasks))
	for name := range def.Tasks {
		indegree[name] = 0
	}
	for name, task := range def.Tasks {
		for _, dep := range task.Depends {
			if _, ok := def.Tasks[dep]; !ok {
				add(v.fail("depends_unknown", fmt.Sprintf("task %q depends on unknown task %q", name, dep), "tasks."+name+".depends"))
				continue
			}
			indegree[name]++
		}
	}
	var entries []string
	for name, degree := range indegree {
		if degree == 0 {
			entries = append(entries, name)
		}
	}
	sort.Strings(entries)
	if len(entries) != 1 {
		message := fmt.Sprintf("exactly one entry task is required (tasks with no depends), found %d", len(entries))
		if len(entries) > 0 {
			message += ": " + strings.Join(entries, ", ")
		}
		add(v.fail("entry_task_count", message, "tasks"))
	}

	// 3. hero@version / skill resolvability; 6. fan_out read-only; 7. budget.
	totalTaskTokens := int64(0)
	// writerScopes collects tasks whose Hero can mutate (writer class); used by
	// the allow_disjoint_writers validation.
	writerScopes := map[string][]string{}
	// heroFacts carries every resolved Hero task to the admission gate, which
	// runs after the loop: the delegation limits are counted per Hero object id
	// across the whole flow, and those totals do not exist yet task by task.
	var heroFacts []heroAdmissionFacts
	// heroAcceptanceLimits carries the resolved Hero of each task so the
	// acceptance check can refuse a leaf the producing Hero does not accept.
	heroAcceptanceLimits := map[string]heroAcceptanceLimit{}
	for name, task := range def.Tasks {
		field := "tasks." + name
		if task.Terminal != nil {
			if task.Terminal.Status != "success" {
				add(v.fail("terminal_status_invalid",
					fmt.Sprintf("task %q terminal status must be \"success\"", name), field+".terminal.status"))
			}
			if task.Terminal.Output != "" {
				if _, ok := def.Outputs[task.Terminal.Output]; !ok {
					add(v.fail("terminal_output_unknown",
						fmt.Sprintf("task %q terminal output %q is not a declared flow output", name, task.Terminal.Output),
						field+".terminal.output"))
				}
			}
			continue
		}
		switch task.Type {
		case domain.FlowTaskCheck:
			if strings.TrimSpace(task.Command) == "" {
				add(v.fail("check_command_required", fmt.Sprintf("task %q check requires a command", name), field+".command"))
				continue
			}
			if !v.allowedCheckExec(task.Command) {
				add(v.fail("check_command_not_allowed",
					fmt.Sprintf("task %q check command is not in the sandbox allowlist", name), field+".command"))
			}
		case domain.FlowTaskHero:
			if strings.TrimSpace(task.Hero) == "" {
				add(v.fail("hero_required", fmt.Sprintf("task %q requires a hero", name), field+".hero"))
				continue
			}
			if strings.HasSuffix(strings.TrimSpace(task.Hero), "@latest") {
				add(v.fail("hero_version_required",
					fmt.Sprintf("task %q hero %q must pin an exact version (handle@version, no latest)", name, task.Hero),
					field+".hero"))
				continue
			}
			// A bare handle is a flow-local reference (resolves flow > shared
			// catalog at freeze time); the resolver enforces that the handle
			// actually resolves, failing loud otherwise.
			info, err := v.Resolver.ResolveHero(ctx, task.Hero)
			if err != nil {
				add(v.fail("hero_not_found", fmt.Sprintf("task %q: %v", name, err), field+".hero"))
				continue
			}
			heroDef := info.Definition
			heroAcceptanceLimits[name] = heroAcceptanceLimit{heroRef: task.Hero, kinds: heroDef.AcceptanceKinds}
			var taskBudgetTokens int64
			if task.Budget != nil && task.Budget.Tokens > 0 {
				taskBudgetTokens = task.Budget.Tokens
			}
			fanOutInstances, fanOutSource := 0, ""
			if task.FanOut != nil {
				fanOutInstances = task.FanOut.Min
				// The list length is a Run-start fact, so publish admits against
				// the declared upper bound. Counting min here would admit a graph
				// whose every real expansion is refused.
				if strings.TrimSpace(task.FanOut.Over) != "" {
					fanOutInstances = task.FanOut.Max
					fanOutSource = "fan_out.max as the upper bound"
				}
			}
			heroFacts = append(heroFacts, heroAdmissionFacts{
				taskName: name, heroRef: task.Hero,
				heroObjectID:     heroObjectID(info.VersionID, task.Hero),
				definition:       heroDef,
				taskBudgetTokens: taskBudgetTokens,
				fanOutInstances:  fanOutInstances,
				fanOutSource:     fanOutSource,
			})
			readOnly := heroAllToolsReadOnly(ctx, v.Resolver, heroDef)
			if task.FanOut != nil {
				over := strings.TrimSpace(task.FanOut.Over)
				// With over, the instance count comes from the frozen list, so
				// min: 0 is how an author says "zero matches is a valid result".
				// max still has to be at least 1: max: 0 would publish and then
				// fail every non-empty list at Run start.
				minimum := 1
				if over != "" {
					minimum = 0
				}
				if task.FanOut.Min < minimum || task.FanOut.Max < task.FanOut.Min ||
					(v.MaxFanOut > 0 && task.FanOut.Max > v.MaxFanOut) {
					add(v.fail("fan_out_range_invalid",
						fmt.Sprintf("task %q fan_out range %d..%d is invalid", name, task.FanOut.Min, task.FanOut.Max),
						field+".fanOut"))
				}
				if over != "" {
					if task.FanOut.Max < 1 {
						add(v.fail("fan_out_over_max_required",
							fmt.Sprintf("task %q fan_out.over requires max >= 1; the list length is bounded by max", name),
							field+".fanOut.max"))
					}
					port, declared := def.Inputs[over]
					if !declared {
						add(v.fail("fan_out_over_unknown_input",
							fmt.Sprintf("task %q fan_out.over %q is not a declared flow input", name, over),
							field+".fanOut.over"))
					} else if port.Type != domain.PortTypeList {
						add(v.fail("fan_out_over_not_list",
							fmt.Sprintf("task %q fan_out.over %q is a %q input; fan_out expands a list input", name, over, port.Type),
							field+".fanOut.over"))
					} else if !listItemsValid(port) {
						add(v.fail("fan_out_over_items_unsupported",
							fmt.Sprintf("task %q fan_out.over %q declares items %q; fan_out expands lists of scalars or objects with declared itemFields", name, over, port.Items),
							field+".fanOut.over"))
					}
				}
				if !readOnly {
					add(v.fail("fan_out_not_read_only",
						fmt.Sprintf("task %q fan_out requires the Hero allowlist to be fully read-only", name),
						field+".fanOut"))
				}
			}
			// Writer class: any mutation-capable task is a candidate for the
			// disjoint-writes parallel lane; declared scopes are validated here
			// regardless of the flow flag (catches typos early).
			if !readOnly {
				for _, w := range task.Writes {
					if err := ValidateWritesScope(w); err != nil {
						add(v.fail("writes_glob_invalid",
							fmt.Sprintf("task %q writes scope %q: %v", name, w, err),
							field+".writes"))
					}
				}
				writerScopes[name] = task.Writes
			}
			effectiveTokens := heroDef.DelegationPolicy.BudgetCeiling.MaxTotalTokens
			if taskBudgetTokens > 0 {
				effectiveTokens = taskBudgetTokens
				totalTaskTokens += effectiveTokens
			}
			// Tasks without an explicit budget contribute 0 to the publish-time
			// sum: their effective ceiling is the Hero's, which the runtime flow
			// budget still caps unconditionally.
			for _, skill := range task.Skills {
				if !v.Resolver.KnownSkill(ctx, skill) {
					add(v.fail("skill_not_found", fmt.Sprintf("task %q references unknown skill %q", name, skill), field+".skills"))
				}
			}
		default:
			add(v.fail("task_type_invalid", fmt.Sprintf("task %q has unsupported type %q", name, task.Type), field+".type"))
		}
		// 5. goal variable references (per task).
		v.validateGoalReferences(ctx, add, def, name, task)
	}

	// 3b. Hero admission. One gate for every Hero task, run with the flow-level
	// delegation totals: a Graph's child Runs impose a fixed admission shape
	// (auto_within_budget, task_only, host caller, single lane), and the
	// delegation limits are counted per Hero object id across the flow. The same
	// gate runs at Run start (graphrun freeze), so a graph that violates it fails
	// at publish instead of publishing and then failing when the user presses Run.
	validateHeroAdmission(heroFacts, add)

	// 4. DAG acyclicity + convergence back-edge binding.
	validateTopology(add, def)
	validateBranchRouting(add, def)
	// 2b. Multiple terminals are allowed only when every pair is mutually
	// exclusive; otherwise the runtime terminal gate could find two unlocked.
	validateTerminalExclusivity(add, def)
	// Every declared flow output port must name a producer that can actually fill
	// it, so provenance is decided at publish rather than guessed at completion.
	v.validateFlowOutputBindings(add, def)

	// Infra hold: a delay is not a licence to wait forever.
	validateInfraHoldBounds(add, def)

	// Parallelism: ready-set dispatch bounds + the disjoint-writers opt-in gate.
	if def.Parallelism != nil {
		if def.Parallelism.Max < 1 || def.Parallelism.Max > domain.MaxFlowParallelismMax {
			add(v.fail("parallelism_max_invalid",
				fmt.Sprintf("flow parallelism.max must be 1..%d", domain.MaxFlowParallelismMax),
				"parallelism.max"))
		}
		if def.Parallelism.AllowDisjointWriters {
			writerNames := make([]string, 0, len(writerScopes))
			for name := range writerScopes {
				writerNames = append(writerNames, name)
			}
			sort.Strings(writerNames)
			for _, name := range writerNames {
				if len(writerScopes[name]) == 0 {
					add(v.fail("disjoint_writers_unscoped",
						fmt.Sprintf("task %q is a writer but declares no writes scope; allow_disjoint_writers requires every writer to declare a non-empty writes scope", name),
						"tasks."+name+".writes"))
				}
			}
			for i := 0; i < len(writerNames); i++ {
				for j := i + 1; j < len(writerNames); j++ {
					a, b := writerScopes[writerNames[i]], writerScopes[writerNames[j]]
					if !writesDisjoint(a, b) {
						add(v.fail("disjoint_writers_overlap",
							fmt.Sprintf("writer tasks %q and %q declare overlapping writes scopes %v vs %v",
								writerNames[i], writerNames[j], a, b),
							"parallelism.allowDisjointWriters"))
					}
				}
			}
		}
		switch def.Parallelism.Isolation {
		case "", domain.FlowIsolationWorktree:
		default:
			add(v.fail("isolation_invalid",
				fmt.Sprintf("flow parallelism.isolation must be %q or empty", domain.FlowIsolationWorktree),
				"parallelism.isolation"))
		}
		if def.Parallelism.Isolation == domain.FlowIsolationWorktree {
			writerNames := make([]string, 0, len(writerScopes))
			for name := range writerScopes {
				writerNames = append(writerNames, name)
			}
			sort.Strings(writerNames)
			for _, name := range writerNames {
				if len(writerScopes[name]) == 0 {
					add(v.fail("isolation_writers_unscoped",
						fmt.Sprintf("task %q is a writer but declares no writes scope; parallelism.isolation=worktree requires every writer to declare a non-empty writes scope", name),
						"tasks."+name+".writes"))
				}
				// Stage 1 isolates a single writer per worktree. fan_out dispatches
				// one child per instance through a separate path with no per-instance
				// worktree, so a fan_out writer would silently share the canonical
				// root while the flow claims isolation. Reject it at publish.
				if def.Tasks[name].FanOut != nil {
					add(v.fail("isolation_fanout_writer",
						fmt.Sprintf("task %q is a fan_out writer; parallelism.isolation=worktree does not support fan_out writers (Stage 1 isolates a single writer)", name),
						"tasks."+name+".fanOut"))
				}
			}
		}
	}

	// 7. flow-level total budget mandatory and >= sum of task budgets.
	if def.Budget.MaxTotalTokens < 1 {
		add(v.fail("flow_budget_required", "flow budget.maxTotalTokens is required and must be positive", "budget.maxTotalTokens"))
	} else if totalTaskTokens > def.Budget.MaxTotalTokens {
		add(v.fail("flow_budget_exceeded",
			fmt.Sprintf("flow budget.maxTotalTokens %d is below the sum of task budgets %d", def.Budget.MaxTotalTokens, totalTaskTokens),
			"budget.maxTotalTokens"))
	}

	// 8. no secret / credential / absolute path / standing approval.
	scanSecrets(add, def)

	// 9. task-node keys the lenient parser dropped. Parsing stays lenient so the
	// read path (editor load, revision load, forward compatibility) keeps working;
	// publish is where a typo must fail instead of silently disabling a clause.
	validateUnknownTaskFields(add, def)

	// 10. acceptance clause syntax and targets.
	validateAcceptance(add, def, heroAcceptanceLimits)

	// 11. context mode: what a task's assignment carries beyond the goal.
	validateContextMode(add, def)

	// 12. scheduling knobs: retry budget, per-attempt timeout, optional.
	v.validateTaskScheduling(add, def)

	// 13. outputs data contract: port type vocabulary and where outputs may hang.
	validateOutputDeclarations(add, def)

	// 14. conditional edges: declarative predicate branches on structured output.
	validateRoute(add, def)

	// 15. worst-case spend against the declared total. Advisory: the bound is
	// pessimistic, so it warns rather than refusing a graph that would publish.
	// Only on an otherwise-valid graph: an estimate over a definition that cannot
	// publish is noise, and every Hero ceiling is known positive here.
	if len(result.Diagnostics) == 0 {
		v.validateBudgetWorstCase(addWarning, def, heroFacts)
	}

	result.Valid = len(result.Diagnostics) == 0
	if result.Valid {
		digest, err := ConfigDigest(def)
		if err == nil {
			result.ConfigDigest = digest
		}
	}
	return result
}

// Acceptance limits enforced at publish time (see the csv-columns leaf).
const (
	maxAcceptanceColumns    = 64
	maxAcceptanceColumnSize = 128
)

// validateTaskScheduling validates the retry budget, the per-attempt timeout and
// the shapes a knob cannot be honoured on: `retry`/`timeout_ms` need one attempt
// (no terminal or check gate); a fan_out parent retries per instance so it may
// declare retry but not timeout_ms; `optional` cannot be kept on a terminal
// (never fails) or a routing gate (a failed gate selects no branch, stranding both
// targets); a dependent reading an optional output is refused by validateGoalReferences.
func (v *Validator) validateTaskScheduling(add func(ValidationDiagnostic), def *domain.FlowDefinition) {
	names := make([]string, 0, len(def.Tasks))
	for name := range def.Tasks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		task := def.Tasks[name]
		field := "tasks." + name
		retry, timeout := task.Retry != nil, task.TimeoutMS != 0
		if contextModeUnsupportedKind(task) == "fan_out" {
			// fan_out retries per instance (each instance is its own child Run),
			// so retry is meaningful and bounded by retry.max per instance.
			// timeout_ms still has no single child assignment to bound.
			if timeout {
				add(v.fail("scheduling_unsupported", fmt.Sprintf("task %q is a fan_out task and cannot declare timeout_ms", name), field+".timeout_ms"))
			}
			if retry && (task.Retry.Max < 1 || task.Retry.Max > domain.MaxFlowTaskRetry) {
				add(v.fail("retry_invalid", fmt.Sprintf("task %q retry.max must be 1..%d (it counts extra attempts per instance, so 2 means at most 3 dispatches)", name, domain.MaxFlowTaskRetry), field+".retry.max"))
			}
			continue
		}
		if kind := contextModeUnsupportedKind(task); kind != "" {
			if retry {
				add(v.fail("scheduling_unsupported", fmt.Sprintf("task %q is a %s task and cannot declare retry", name, kind), field+".retry"))
			}
			if timeout {
				add(v.fail("scheduling_unsupported", fmt.Sprintf("task %q is a %s task and cannot declare timeout_ms", name, kind), field+".timeout_ms"))
			}
			if task.Optional && task.Terminal != nil {
				add(v.fail("scheduling_unsupported", fmt.Sprintf("task %q is a terminal task and cannot declare optional: a terminal never fails, so the flag would be ignored", name), field+".optional"))
			} else if task.Optional && task.Type == domain.FlowTaskCheck && task.Next != nil {
				add(v.fail("scheduling_unsupported", fmt.Sprintf("task %q is a check gate that declares next and cannot declare optional: a failed gate selects no branch, so both targets stay inactive and the flow has nothing left to run", name), field+".optional"))
			}
			continue
		}
		if retry && (task.Retry.Max < 1 || task.Retry.Max > domain.MaxFlowTaskRetry) {
			add(v.fail("retry_invalid", fmt.Sprintf("task %q retry.max must be 1..%d (it counts extra attempts, so 2 means at most 3 dispatches)", name, domain.MaxFlowTaskRetry), field+".retry.max"))
		}
		if timeout && (task.TimeoutMS < domain.MinFlowTaskTimeoutMS || task.TimeoutMS > domain.MaxFlowTaskTimeoutMS) {
			add(v.fail("timeout_invalid", fmt.Sprintf("task %q timeout_ms must be %d..%d", name, domain.MinFlowTaskTimeoutMS, domain.MaxFlowTaskTimeoutMS), field+".timeout_ms"))
		}
	}
}

func (v *Validator) validateGoalReferences(ctx context.Context, add func(ValidationDiagnostic), def *domain.FlowDefinition,
	taskName string, task domain.FlowTask) {
	depends := make(map[string]bool)
	for _, dep := range task.Depends {
		depends[dep] = true
	}
	for _, ref := range parseGoalReferences(task.Goal) {
		field := "tasks." + taskName + ".goal"
		switch ref.Kind {
		case refInput:
			if _, ok := def.Inputs[ref.Name]; !ok {
				add(v.fail("goal_input_unknown", fmt.Sprintf("task %q references unknown input %q", taskName, ref.Name), field))
			}
		case refTask:
			if !depends[ref.Task] {
				add(v.fail("goal_task_out_of_scope",
					fmt.Sprintf("task %q may only reference outputs of its depends tasks, not %q", taskName, ref.Task), field))
			}
			if producer, ok := def.Tasks[ref.Task]; ok && producer.Optional {
				add(v.fail("optional_output_referenced", fmt.Sprintf("task %q is optional but its output is read by task %q's goal; a failed optional task has no output to supply, so either drop optional or stop reading {task.%s.output}", ref.Task, taskName, ref.Task), "tasks."+ref.Task+".optional"))
			}
			// Only the first segment is checked, and only when the producer
			// declared a schema: deeper paths keep their runtime resolution,
			// and a producer without outputs stays additive.
			if producer, ok := def.Tasks[ref.Task]; ok && len(producer.Outputs) > 0 {
				if first, check := outputRefFirstField(ref.Path); check {
					if _, declared := producer.Outputs[first]; !declared {
						add(v.fail("goal_ref_unknown_field",
							fmt.Sprintf("task %q reads {task.%s.output.%s} but task %q declares no output field %q", taskName, ref.Task, first, ref.Task, first), field))
					}
				}
			}
		case refFlowVars:
			// flow.vars.y is allowed; the value is provided at run time.
		case refItem:
			// {item} is bound per instance from the over list, so it only means
			// something where there is a list. Elsewhere - including a min-only
			// fan_out - it would reach the child as the literal text "{item}".
			if task.FanOut == nil {
				add(v.fail("item_ref_without_fan_out",
					fmt.Sprintf("task %q uses {item} but declares no fan_out", taskName), field))
			} else if strings.TrimSpace(task.FanOut.Over) == "" {
				add(v.fail("item_ref_without_fan_out",
					fmt.Sprintf("task %q uses {item} but its fan_out declares no over; there is no list to bind", taskName), field))
			}
		case refItemField:
			// {item.field} reads a field of an object element, so it needs the
			// same list binding as {item}, and that list must declare objects.
			if task.FanOut == nil || strings.TrimSpace(task.FanOut.Over) == "" {
				add(v.fail("item_ref_without_fan_out",
					fmt.Sprintf("task %q uses {%s} but declares no fan_out over a list; there is no element to read", taskName, ref.Raw), field))
			} else if port, ok := def.Inputs[strings.TrimSpace(task.FanOut.Over)]; !ok || port.Items != domain.PortTypeObject {
				add(v.fail("fan_out_item_field_unsupported",
					fmt.Sprintf("task %q uses {%s}; the over list's elements are scalars, so {item} has no fields", taskName, ref.Raw), field))
			} else if first, check := itemRefFirstField(ref.Path); check {
				if _, declared := port.ItemFields[first]; !declared {
					add(v.fail("fan_out_item_field_unknown",
						fmt.Sprintf("task %q reads {%s} but the over list's object elements declare no field %q", taskName, ref.Raw, first), field))
				}
			}
		case refForbidden:
			add(v.fail("goal_reference_forbidden", fmt.Sprintf("task %q uses forbidden goal reference {%s}", taskName, ref.Raw), field))
		case refMalformed:
			add(v.fail("goal_reference_malformed", fmt.Sprintf("task %q has malformed goal reference {%s}", taskName, ref.Raw), field))
		}
	}
}

func validateTopology(add func(ValidationDiagnostic), def *domain.FlowDefinition) {
	// Graph without convergence back-edges must be acyclic; every convergence
	// rule must bind an actual back-edge (to must reach from in the DAG).
	convergence := make(map[[2]string]int) // [from,to] -> maxRounds
	for _, rule := range def.Convergence {
		key := [2]string{rule.From, rule.To}
		convergence[key] = rule.MaxRounds
		if rule.MaxRounds < 1 || (maxRoundsLimit > 0 && rule.MaxRounds > maxRoundsLimit) {
			add(ValidationDiagnostic{Code: "convergence_rounds_invalid",
				Message: fmt.Sprintf("convergence %s->%s maxRounds must be between 1 and %d", rule.From, rule.To, maxRoundsLimit),
				Field:   "convergence"})
		}
		if _, ok := def.Tasks[rule.From]; !ok {
			add(ValidationDiagnostic{Code: "convergence_from_unknown",
				Message: fmt.Sprintf("convergence from task %q does not exist", rule.From), Field: "convergence"})
		}
		if _, ok := def.Tasks[rule.To]; !ok {
			add(ValidationDiagnostic{Code: "convergence_to_unknown",
				Message: fmt.Sprintf("convergence to task %q does not exist", rule.To), Field: "convergence"})
		}
	}
	// Reachability and acyclicity check.
	children := make(map[string][]string, len(def.Tasks))
	indegree := make(map[string]int, len(def.Tasks))
	for name := range def.Tasks {
		indegree[name] = 0
	}
	for name, task := range def.Tasks {
		for _, dep := range task.Depends {
			if _, ok := def.Tasks[dep]; !ok {
				continue
			}
			if _, isBackEdge := convergence[[2]string{name, dep}]; isBackEdge {
				continue // declared back-edge: removed for the acyclicity check
			}
			children[dep] = append(children[dep], name)
			indegree[name]++
		}
	}
	var ready []string
	for name, degree := range indegree {
		if degree == 0 {
			ready = append(ready, name)
		}
	}
	sort.Strings(ready)
	processed := 0
	for len(ready) > 0 {
		name := ready[0]
		ready = ready[1:]
		processed++
		for _, child := range children[name] {
			indegree[child]--
			if indegree[child] == 0 {
				ready = append(ready, child)
				sort.Strings(ready)
			}
		}
	}
	if processed != len(def.Tasks) {
		add(ValidationDiagnostic{Code: "dag_cycle",
			Message: "flow task graph contains a cycle outside the declared convergence back-edges", Field: "tasks"})
	}
	// Every convergence rule must form an actual loop: `to` must reach `from`
	// through depends edges (so the back-edge closes a real cycle).
	reachable := reachabilityMatrix(def.Tasks, convergence)
	for _, rule := range def.Convergence {
		if !reachable[rule.To][rule.From] {
			add(ValidationDiagnostic{Code: "convergence_not_a_loop",
				Message: fmt.Sprintf("convergence %s->%s does not form an actual loop: %s cannot reach %s through depends edges",
					rule.From, rule.To, rule.To, rule.From),
				Field: "convergence"})
		}
	}
}

const maxRoundsLimit = 100

// validateBranchRouting enforces the Phase 2 check-gate branch contract
// (v2 §5.2 next): keys are pass/fail only; targets exist, are downstream of
// the check, and differ; one task is never claimed by two different checks.
func validateBranchRouting(add func(ValidationDiagnostic), def *domain.FlowDefinition) {
	reach := reachabilityMatrix(def.Tasks, map[[2]string]int{})
	claimedBy := make(map[string]string)
	for name, task := range def.Tasks {
		if task.Type != domain.FlowTaskCheck {
			continue
		}
		passTarget := strings.TrimSpace(task.Next["pass"])
		failTarget := strings.TrimSpace(task.Next["fail"])
		if _, ok := task.Next["pass"]; ok {
			if passTarget == "" {
				add(ValidationDiagnostic{Code: "next_target_unknown",
					Message: fmt.Sprintf("check %q next.pass references an unknown task", name), Field: "tasks." + name + ".next"})
			} else if _, exists := def.Tasks[passTarget]; !exists {
				add(ValidationDiagnostic{Code: "next_target_unknown",
					Message: fmt.Sprintf("check %q next.pass references unknown task %q", name, passTarget), Field: "tasks." + name + ".next"})
			} else {
				if !reach[name][passTarget] {
					add(ValidationDiagnostic{Code: "next_target_not_downstream",
						Message: fmt.Sprintf("check %q next.pass target %q is not downstream of the check", name, passTarget),
						Field:   "tasks." + name + ".next"})
				}
				if other, dup := claimedBy[passTarget]; dup && other != name {
					add(ValidationDiagnostic{Code: "next_target_conflict",
						Message: fmt.Sprintf("task %q is claimed by both check %q and check %q", passTarget, other, name),
						Field:   "tasks." + name + ".next"})
				} else {
					claimedBy[passTarget] = name
				}
			}
		}
		if _, ok := task.Next["fail"]; ok {
			if failTarget == "" {
				add(ValidationDiagnostic{Code: "next_target_unknown",
					Message: fmt.Sprintf("check %q next.fail references an unknown task", name), Field: "tasks." + name + ".next"})
			} else if _, exists := def.Tasks[failTarget]; !exists {
				add(ValidationDiagnostic{Code: "next_target_unknown",
					Message: fmt.Sprintf("check %q next.fail references unknown task %q", name, failTarget), Field: "tasks." + name + ".next"})
			} else {
				if !reach[name][failTarget] {
					add(ValidationDiagnostic{Code: "next_target_not_downstream",
						Message: fmt.Sprintf("check %q next.fail target %q is not downstream of the check", name, failTarget),
						Field:   "tasks." + name + ".next"})
				}
				if other, dup := claimedBy[failTarget]; dup && other != name {
					add(ValidationDiagnostic{Code: "next_target_conflict",
						Message: fmt.Sprintf("task %q is claimed by both check %q and check %q", failTarget, other, name),
						Field:   "tasks." + name + ".next"})
				} else {
					claimedBy[failTarget] = name
				}
			}
		}
		if passTarget != "" && passTarget == failTarget {
			add(ValidationDiagnostic{Code: "next_target_same",
				Message: fmt.Sprintf("check %q next.pass and next.fail must differ", name), Field: "tasks." + name + ".next"})
		}
	}
}

// branchCondition is the set of branch decisions a task requires to be reached
// (branching handle -> decision: "pass"/"fail" for a check gate, "route:"+target
// for a conditional edge). conflict marks a condition that demands two different
// decisions on one branch: such a task is unreachable, so it can never be unlocked
// together with anything.
type branchCondition struct {
	decisions map[string]string
	conflict  bool
}

func newBranchCondition() *branchCondition {
	return &branchCondition{decisions: map[string]string{}}
}

// mergeCondition unions other into cond, flagging a conflict when both demand
// different decisions on the same gate.
func mergeCondition(cond, other *branchCondition) *branchCondition {
	if other == nil {
		return cond
	}
	if other.conflict {
		cond.conflict = true
	}
	for gate, decision := range other.decisions {
		if existing, ok := cond.decisions[gate]; ok && existing != decision {
			cond.conflict = true
			continue
		}
		cond.decisions[gate] = decision
	}
	return cond
}

// extendCondition returns a copy of cond that additionally requires the given
// decision on gate.
func extendCondition(cond *branchCondition, gate, decision string) *branchCondition {
	out := newBranchCondition()
	mergeCondition(out, cond)
	if existing, ok := out.decisions[gate]; ok && existing != decision {
		out.conflict = true
	}
	out.decisions[gate] = decision
	return out
}

// exclusiveWith reports whether two conditions conflict on at least one gate.
// An unreachable (conflicting) condition can never be unlocked, so it is
// exclusive with anything.
func exclusiveWith(a, b *branchCondition) bool {
	if a == nil || b == nil {
		return false
	}
	if a.conflict || b.conflict {
		return true
	}
	for gate, decision := range a.decisions {
		if other, ok := b.decisions[gate]; ok && other != decision {
			return true
		}
	}
	return false
}

// sharedGateDecision returns the first gate (in sorted order) both conditions
// route through with the same decision.
func sharedGateDecision(a, b *branchCondition) (string, string, bool) {
	if a == nil || b == nil {
		return "", "", false
	}
	gates := make([]string, 0, len(a.decisions))
	for gate := range a.decisions {
		gates = append(gates, gate)
	}
	sort.Strings(gates)
	for _, gate := range gates {
		if other, ok := b.decisions[gate]; ok && other == a.decisions[gate] {
			return gate, a.decisions[gate], true
		}
	}
	return "", "", false
}

// branchClaim is one branch (check gate or conditional edge) into a task handle.
type branchClaim struct {
	gate     string
	decision string
}

// branchConditions computes every task's branch condition in dependency order.
// ok is false when the graph has no DAG order (dag_cycle owns that diagnostic).
// A branching task's targets (a check gate's pass/fail, a conditional edge's
// route targets) extend its condition with the decision that selects them; every
// other task merges its depends.
func branchConditions(def *domain.FlowDefinition) (map[string]*branchCondition, bool) {
	backEdges := make(map[[2]string]bool, len(def.Convergence))
	for _, rule := range def.Convergence {
		backEdges[[2]string{rule.From, rule.To}] = true
	}
	tasks := make(map[string]domain.FlowTask, len(def.Tasks))
	for name, task := range def.Tasks {
		depends := make([]string, 0, len(task.Depends))
		for _, dep := range task.Depends {
			if backEdges[[2]string{name, dep}] {
				continue
			}
			if _, ok := def.Tasks[dep]; !ok {
				continue
			}
			depends = append(depends, dep)
		}
		task.Depends = depends
		tasks[name] = task
	}
	order, err := TopologicalOrder(tasks)
	if err != nil {
		return nil, false
	}
	// Check gates and conditional edges claim their targets through one
	// projection (branchClaims), in sorted task order so the message is stable.
	// Each target demands a distinct decision on its branching task, so two
	// branch-separated terminals are mutually exclusive. The condition model is
	// order-independent.
	claims := make(map[string][]branchClaim)
	for target, extra := range branchClaims(def) {
		claims[target] = append(claims[target], extra...)
	}
	conditions := make(map[string]*branchCondition, len(order))
	for _, name := range order {
		cond := newBranchCondition()
		for _, dep := range tasks[name].Depends {
			mergeCondition(cond, conditions[dep])
		}
		for _, claim := range claims[name] {
			mergeCondition(cond, extendCondition(conditions[claim.gate], claim.gate, claim.decision))
		}
		conditions[name] = cond
	}
	return conditions, true
}

// validateFlowOutputBindings makes every declared flow output port's producer
// explicit and checkable at publish. A port binds to its `from` task, or to the
// task whose handle equals the port name; a port with neither is rejected here
// rather than guessed at runtime.
//
// The guessing it replaces was not even consistent: the terminal exit bound a port
// to the terminal's first dependency, while the all-completed exit bound it to the
// alphabetically-last completed task. One graph could therefore report different
// provenance depending on which way it ended — the opposite of what an auditable
// output contract is for.
//
// Only a hero task can fill a port: a terminal task runs no child and a check task
// submits a verdict, so neither has an output to bind. Pointing a port at one is
// rejected here instead of failing when the flow completes.
func (v *Validator) validateFlowOutputBindings(add func(ValidationDiagnostic), def *domain.FlowDefinition) {
	// A terminal that names a port must bind it to a task that can submit one. The
	// binding is resolved with the same function the runtime uses, so a graph is
	// published with the provenance it will run with.
	for name, task := range def.Tasks {
		if task.Terminal == nil {
			continue
		}
		field := "tasks." + name + ".terminal"
		if task.Terminal.From != "" {
			v.checkOutputProducer(add, def, task.Terminal.From, field+".from")
		}
		if task.Terminal.Output == "" {
			continue
		}
		producer, ok := domain.FlowOutputProducer(*def, task.Terminal.Output, &task)
		if !ok {
			add(v.fail("flow_output_producer_unknown",
				fmt.Sprintf("task %q terminal output %q has no producing task: declare terminal.from, or outputs.%s.from, or name the port after its producing task",
					name, task.Terminal.Output, task.Terminal.Output),
				field+".output"))
			continue
		}
		v.checkOutputProducer(add, def, producer, field+".output")
	}
	for name, port := range def.Outputs {
		field := "outputs." + name
		if port.From != "" {
			v.checkOutputProducer(add, def, port.From, field)
		}
		if _, ok := domain.FlowOutputProducer(*def, name, nil); ok {
			continue
		}
		// A port only a branch terminal can bind is legitimate: the same port is
		// produced by a different task on each branch, so it has no single
		// flow-level producer. Every terminal naming it was checked above.
		if namedByTerminal(def, name) {
			continue
		}
		add(v.fail("flow_output_producer_unknown",
			fmt.Sprintf("flow output %q has no producing task: declare `from` naming a task, or name the port after the task that produces it", name),
			field))
	}
	// `from` names a producer, which only a flow output port has. Accepting it on
	// an input or a task output would be a declaration the runtime silently ignores.
	for name, port := range def.Inputs {
		if port.From != "" {
			add(v.fail("port_from_not_supported",
				fmt.Sprintf("input %q cannot declare `from`: only a flow output port names a producing task", name),
				"inputs."+name))
		}
	}
	for name, task := range def.Tasks {
		for portName, port := range task.Outputs {
			if port.From != "" {
				add(v.fail("port_from_not_supported",
					fmt.Sprintf("task %q output %q cannot declare `from`: only a flow output port names a producing task", name, portName),
					"tasks."+name+".outputs."+portName))
			}
		}
	}
}

// checkOutputProducer refuses a producer that cannot submit an output. Only a hero
// task runs a child that submits a result: a terminal runs no child and a check task
// submits a verdict, so binding a port to either would fail when the flow completes.
func (v *Validator) checkOutputProducer(add func(ValidationDiagnostic), def *domain.FlowDefinition, producer, field string) {
	task, ok := def.Tasks[producer]
	if !ok {
		add(v.fail("flow_output_producer_unknown",
			fmt.Sprintf("producing task %q does not exist in this flow", producer), field))
		return
	}
	if task.Terminal != nil || task.Type == domain.FlowTaskCheck {
		add(v.fail("flow_output_producer_no_output",
			fmt.Sprintf("task %q cannot produce a flow output: only a hero task submits an output", producer), field))
	}
}

func namedByTerminal(def *domain.FlowDefinition, portName string) bool {
	for _, task := range def.Tasks {
		if task.Terminal != nil && task.Terminal.Output == portName {
			return true
		}
	}
	return false
}

// validateTerminalExclusivity enforces the multi-terminal contract: a flow may
// declare any number of terminals as long as every pair is mutually exclusive,
// i.e. at least one check gate demands pass for one and fail for the other. The
// canonical branch shape (one terminal per gate branch) stays valid because the
// unselected branch stays pending forever. Pairs that could be unlocked
// together are reported once, naming both handles.
func validateTerminalExclusivity(add func(ValidationDiagnostic), def *domain.FlowDefinition) {
	var terminals []string
	for name, task := range def.Tasks {
		if task.Terminal != nil {
			terminals = append(terminals, name)
		}
	}
	if len(terminals) < 2 {
		return
	}
	sort.Strings(terminals)
	conditions, ok := branchConditions(def)
	if !ok {
		return // dag_cycle already reported; no conditions to compare
	}
	var problems []string
	for i := 0; i < len(terminals); i++ {
		for j := i + 1; j < len(terminals); j++ {
			a, b := terminals[i], terminals[j]
			if exclusiveWith(conditions[a], conditions[b]) {
				continue
			}
			message := fmt.Sprintf("terminal tasks %q and %q are not mutually exclusive", a, b)
			if gate, decision, ok := sharedGateDecision(conditions[a], conditions[b]); ok {
				message += fmt.Sprintf(" (both require check gate %q to %s)", gate, decision)
			}
			problems = append(problems, message+": no check gate separates them, so both can be unlocked at once")
		}
	}
	if len(problems) == 0 {
		return
	}
	add(ValidationDiagnostic{Code: "terminal_not_exclusive", Message: strings.Join(problems, "; "), Field: "tasks"})
}

// reachabilityMatrix computes transitive reachability over the DAG (without
// convergence back-edges). It reads `depends` ONLY: `contextFrom` is a context
// subscription, not an edge, so it must not affect reachability, cycle
// detection, TaskOrder or the finality checks below.
func reachabilityMatrix(tasks map[string]domain.FlowTask, backEdges map[[2]string]int) map[string]map[string]bool {
	reach := make(map[string]map[string]bool, len(tasks))
	for name := range tasks {
		reach[name] = map[string]bool{name: true}
	}
	for name, task := range tasks {
		for _, dep := range task.Depends {
			if _, isBackEdge := backEdges[[2]string{name, dep}]; isBackEdge {
				continue
			}
			if _, ok := tasks[dep]; !ok {
				continue
			}
			reach[dep][name] = true
		}
	}
	// Floyd-like closure (small graphs; deterministic).
	for k := range tasks {
		for i := range tasks {
			if reach[i][k] {
				for j := range tasks {
					if reach[k][j] {
						reach[i][j] = true
					}
				}
			}
		}
	}
	return reach
}

func heroAllToolsReadOnly(ctx context.Context, resolver Resolver, heroDef domain.HeroDefinition) bool {
	if heroDef.Authority != domain.HeroAuthorityReadOnly {
		return false
	}
	for _, tool := range heroDef.AllowedTools {
		if !resolver.ToolReadOnly(ctx, tool) {
			return false
		}
	}
	return true
}

// ValidateWritesScope checks a single writes-scope glob: relative path, no
// traversal, no leading slash, and only glob metacharacters we understand.
//
// It is exported because the Graph authoring format declares the same field and
// publishes through a different validator; both surfaces must reject the same
// scopes rather than each inventing its own rules.
func ValidateWritesScope(scope string) error {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return errors.New("empty scope")
	}
	if strings.HasPrefix(scope, "/") {
		return errors.New("must be relative to /workspace (no leading slash)")
	}
	if strings.HasPrefix(scope, "..") {
		return errors.New("must not escape the workspace (no .. segments)")
	}
	for _, seg := range strings.Split(scope, "/") {
		if seg == ".." {
			return errors.New("must not escape the workspace (no .. segments)")
		}
		if seg != "" && strings.ContainsAny(seg, "\\:\";|&`${}()") {
			return fmt.Errorf("segment %q contains unsupported characters", seg)
		}
	}
	return nil
}

// literalPrefix returns everything up to the first glob metacharacter, or the
// whole pattern if none. Two scopes are conservatively disjoint only when
// neither literal prefix is a prefix of the other: if either prefix extends
// the other they may match a common path, so they are treated as overlapping.
func literalPrefix(pattern string) string {
	for i, r := range pattern {
		if r == '*' || r == '?' || r == '[' {
			return pattern[:i]
		}
	}
	return pattern
}

// writesDisjoint reports whether two writes-scope sets cannot match any common
// workspace path. Empty set means "whole workspace" and overlaps everything.
// This is a conservative static approximation: overlapping literals at any
// prefix point disqualify parallelism (scheduling-only; no runtime scope
// enforcement today).
func writesDisjoint(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for _, pa := range a {
		for _, pb := range b {
			pa, pb = strings.TrimSpace(pa), strings.TrimSpace(pb)
			if pa == "" || pb == "" {
				return false
			}
			prefA, prefB := literalPrefix(pa), literalPrefix(pb)
			if strings.HasPrefix(prefA, prefB) || strings.HasPrefix(prefB, prefA) {
				return false
			}
		}
	}
	return true
}

// --- Goal reference parsing ---

type refKind int

const (
	refInput refKind = iota
	refTask
	refFlowVars
	refItem
	refItemField
	refForbidden
	refMalformed
)

type goalRef struct {
	Kind refKind
	Raw  string
	Name string
	Task string
	Path string
}

var goalRefPattern = regexp.MustCompile(`\{([^{}]+)\}`)

// parseGoalReferences extracts every {…} token from a goal template. The
// allowed vocabulary: {inputs.x}, {task.X.output(.field)}, {flow.vars.y}, and
// {item} inside a fan_out task. Anything else is classified forbidden or
// malformed.
func parseGoalReferences(goal string) []goalRef {
	var refs []goalRef
	for _, match := range goalRefPattern.FindAllStringSubmatch(goal, -1) {
		raw := match[1]
		ref := goalRef{Raw: raw, Kind: refMalformed}
		switch {
		case strings.HasPrefix(raw, "inputs."):
			ref.Kind = refInput
			ref.Name = strings.TrimPrefix(raw, "inputs.")
		case strings.HasPrefix(raw, "task."):
			rest := strings.TrimPrefix(raw, "task.")
			task, path, _ := strings.Cut(rest, ".")
			ref.Kind = refTask
			ref.Task = strings.TrimSpace(task)
			ref.Path = path
		case raw == "flow.vars" || strings.HasPrefix(raw, "flow.vars."):
			ref.Kind = refFlowVars
		case raw == "item":
			ref.Kind = refItem
		case strings.HasPrefix(raw, "item."):
			ref.Kind = refItemField
			ref.Path = strings.TrimPrefix(raw, "item.")
		case strings.HasPrefix(raw, "prev."):
			ref.Kind = refForbidden
		default:
			ref.Kind = refForbidden
		}
		refs = append(refs, ref)
	}
	return refs
}

// --- Secret / path scan ---

var (
	secretKeyPattern = regexp.MustCompile(`(?i)(api[_-]?key|secret|password|passwd|authorization|bearer[ =]|token[ =])`)
	standingApproval = regexp.MustCompile(`(?i)standing[ _-]?approval|always[ _-]?approve|auto[ _-]?approve[ _-]?everything`)
	absolutePath     = regexp.MustCompile(`(^|[[:space:]=]["']?)(/[/A-Za-z0-9_.-]+|~[/A-Za-z0-9_.-]+)`)
)

func scanSecrets(add func(ValidationDiagnostic), def *domain.FlowDefinition) {
	scan := func(field, text string) {
		if text == "" {
			return
		}
		if secretKeyPattern.MatchString(text) {
			add(ValidationDiagnostic{Code: "secret_present",
				Message: "flow definition must not contain secret-like content (keys, tokens, passwords)", Field: field})
		}
		if standingApproval.MatchString(text) {
			add(ValidationDiagnostic{Code: "standing_approval_present",
				Message: "flow definition must not contain standing-approval language", Field: field})
		}
		if absolutePath.MatchString(text) {
			add(ValidationDiagnostic{Code: "absolute_path_present",
				Message: "flow definition must not contain workspace absolute paths or home references", Field: field})
		}
	}
	scan("description", def.Description)
	for name, task := range def.Tasks {
		field := "tasks." + name
		scan(field+".goal", task.Goal)
		scan(field+".command", task.Command)
	}
}
