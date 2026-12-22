package domain

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Agent Flow (roadmap item 7, governing design 2026-08-05-agent-flow-design-v2.md).
//
// An Agent Flow is a declarative task DAG: each task = hero@version + skills +
// goal + depends (+ optional budget/check/fan-out/terminal). The meta-Run is a
// pure orchestration state machine that coordinates one child Run per task and
// never calls a Provider itself.

// Agent Flow profile source kinds.
const (
	FlowSourceManaged     = "managed"
	FlowSourceProjectFile = "project_file"
)

// FlowSchemaVersion is the only supported flow definition schema version.
const FlowSchemaVersion = 1

// FlowState is the meta-Run state machine.
type FlowState string

const (
	FlowStatePending             FlowState = "pending"
	FlowStateRunning             FlowState = "running"
	FlowStateCompleted           FlowState = "completed"
	FlowStateFailed              FlowState = "failed"
	FlowStateCancelled           FlowState = "cancelled"
	FlowStateConvergenceExceeded FlowState = "convergence_exceeded"
	FlowStateBudgetExceeded      FlowState = "budget_exceeded"
)

// TerminalFlowStates is the one definition of a concluded meta-Run. Terminal()
// reads it and the store renders its SQL list from it, so the state machine and
// the queries that ask "has this flow concluded?" cannot drift apart.
var TerminalFlowStates = []FlowState{
	FlowStateCompleted, FlowStateFailed, FlowStateCancelled,
	FlowStateConvergenceExceeded, FlowStateBudgetExceeded,
}

func (s FlowState) Terminal() bool {
	for _, candidate := range TerminalFlowStates {
		if s == candidate {
			return true
		}
	}
	return false
}

// FlowStateListSQL renders states as a parenthesized SQL literal list. Callers
// pass the state constants and nothing else — no value here reaches it from a
// request — so inlining them into the statement cannot inject anything.
func FlowStateListSQL(states []FlowState) string {
	quoted := make([]string, 0, len(states))
	for _, state := range states {
		quoted = append(quoted, "'"+string(state)+"'")
	}
	return "(" + strings.Join(quoted, ",") + ")"
}

// FlowNodeState is one task checkpoint state.
type FlowNodeState string

const (
	FlowNodePending     FlowNodeState = "pending"
	FlowNodeRunning     FlowNodeState = "running"
	FlowNodeCompleted   FlowNodeState = "completed"
	FlowNodeFailed      FlowNodeState = "failed"
	FlowNodeBlocked     FlowNodeState = "blocked"
	FlowNodeCancelled   FlowNodeState = "cancelled"
	FlowNodeInterrupted FlowNodeState = "interrupted"
)

func (s FlowNodeState) Terminal() bool {
	switch s {
	case FlowNodeCompleted, FlowNodeFailed, FlowNodeBlocked,
		FlowNodeCancelled, FlowNodeInterrupted:
		return true
	default:
		return false
	}
}

// FlowTaskType distinguishes ordinary hero tasks from deterministic check gates.
const (
	FlowTaskHero  = "hero"
	FlowTaskCheck = "check"
)

// FlowPortType is the typed port vocabulary of flow inputs/outputs and task
// handoff values.
const (
	PortTypePath     = "path"
	PortTypeString   = "string"
	PortTypeInt      = "int"
	PortTypeFile     = "file"
	PortTypeArtifact = "artifact"
	PortTypeList     = "list"
	// PortTypeObject is a list element type only: a list port may declare
	// items: object with ItemFields, but object is not a top-level port type
	// (knownPortType excludes it). It exists so PortValueMismatch can match an
	// object element against its declared fields.
	PortTypeObject = "object"
)

// FlowPort declares a typed input/output port. Items names the element type of
// a list port and is meaningless for every other type. Elements are scalars, or
// objects when Items is "object": ItemFields then declares the element's fields
// (field name -> scalar port), checked at publish and freeze so {item.field}
// reads a field the contract guarantees. ItemFields is meaningless unless
// Type is list and Items is object.
type FlowPort struct {
	Type       string              `json:"type" yaml:"type"`
	Required   bool                `json:"required,omitempty" yaml:"required,omitempty"`
	Items      string              `json:"items,omitempty" yaml:"items,omitempty"`
	ItemFields map[string]FlowPort `json:"itemFields,omitempty" yaml:"item_fields,omitempty"`
	// From names the task whose output fills this flow output port. Without it a
	// port binds to the task whose handle equals the port name; a port with neither
	// is rejected at publish. The alternative was guessing, and the two exit paths
	// guessed differently — the terminal's first dependency versus the
	// alphabetically-last completed task — so one graph could report different
	// provenance depending on how it ended.
	From string `json:"from,omitempty" yaml:"from,omitempty"`
}

// FlowBudget is the flow-level total budget. max_total_tokens is mandatory
// (publish rejects a missing value).
type FlowBudget struct {
	MaxTotalTokens int64 `json:"maxTotalTokens" yaml:"max_total_tokens"`
}

// FlowTaskBudget overrides the per-task budget ceiling (tokens only in v1).
type FlowTaskBudget struct {
	Tokens int64 `json:"tokens,omitempty" yaml:"tokens,omitempty"`
}

// FlowFanOut declares a read-only parallel expansion. Without Over the
// orchestrator starts Min instances; with Over it starts one instance per
// element of the frozen list input named by Over, and Min/Max are bounds on
// that count rather than its source. Outputs aggregate in instance order.
type FlowFanOut struct {
	Min  int    `json:"min" yaml:"min"`
	Max  int    `json:"max" yaml:"max"`
	Over string `json:"over,omitempty" yaml:"over,omitempty"`
}

// RouteOp is the declarative predicate vocabulary of a conditional edge. It is
// deliberately data-only: no status operand (completion-status branching is the
// check gate's next{pass,fail}) and no expression/code evaluation.
const (
	RouteOpEq       = "eq"
	RouteOpNeq      = "neq"
	RouteOpContains = "contains"
	RouteOpRegex    = "regex"
	RouteOpGt       = "gt"
	RouteOpLt       = "lt"
)

// FlowRouteWhen is one predicate on a producer task's structured output: read
// Field from Task's recorded payload and compare it to Value with Op. Task must
// be the router itself or an upstream ancestor so the payload exists when the
// router completes; Field is checked against the producer's declared outputs
// only when it declares a schema (additive otherwise).
type FlowRouteWhen struct {
	Task  string `json:"task" yaml:"task"`
	Field string `json:"field" yaml:"field"`
	Op    string `json:"op" yaml:"op"`
	Value any    `json:"value,omitempty" yaml:"value,omitempty"`
}

// FlowRouteEntry selects a downstream target. An entry with no When is the
// fallback; a route must declare exactly one. Entries are ordered: the first
// matching When wins, otherwise the fallback is selected.
type FlowRouteEntry struct {
	When *FlowRouteWhen `json:"when,omitempty" yaml:"when,omitempty"`
	To   string         `json:"to" yaml:"to"`
}

// FlowTerminal declares a terminal task (no child Run; flow completes).
type FlowTerminal struct {
	Status string `json:"status" yaml:"status"` // "success"
	Output string `json:"output,omitempty" yaml:"output,omitempty"`
	// From names the task whose output fills Output on this exit. A branch flow
	// needs it: the same port is produced by a different task on each branch, so a
	// single flow-level producer cannot express the binding. Without it the port's
	// own `from`, a task named after the port, or a sole dependency is used.
	From string `json:"from,omitempty" yaml:"from,omitempty"`
}

// FlowOutputProducer names the task that fills a flow output port, given the
// terminal task the flow ended through (nil for the all-tasks-completed exit).
// ok is false when nothing determines a producer: publish rejects that, and the
// runtime fails loud rather than substituting another task's output.
//
// One definition shared by the validator and both runtime exits, so the binding a
// graph is published with is the binding it runs with. The order is explicit
// declaration first, then the unambiguous cases; a terminal with several
// dependencies and no declaration is ambiguous, not "the first one".
func FlowOutputProducer(def FlowDefinition, portName string, terminal *FlowTask) (string, bool) {
	port, declared := def.Outputs[portName]
	if !declared {
		return "", false
	}
	if terminal != nil && terminal.Terminal != nil && terminal.Terminal.From != "" {
		return terminal.Terminal.From, true
	}
	if port.From != "" {
		return port.From, true
	}
	if _, ok := def.Tasks[portName]; ok {
		return portName, true
	}
	if terminal != nil && len(terminal.Depends) == 1 {
		return terminal.Depends[0], true
	}
	return "", false
}

// FlowTaskRetry is a task's retry budget. Max counts EXTRA attempts, so max: 2
// means at most three dispatches of the same task node.
type FlowTaskRetry struct {
	Max int `json:"max" yaml:"max"`
}

// Scheduling limits of the retry/timeout knobs. They are enforced at publish
// time (retry_invalid / timeout_invalid) and are the only values the
// orchestrator has to handle.
const (
	// MaxFlowTaskRetry bounds retry.max.
	MaxFlowTaskRetry = 5
	// MinFlowTaskTimeoutMS bounds timeout_ms from below: a ceiling under a
	// second is a race against the poll interval, not a decision.
	MinFlowTaskTimeoutMS int64 = 1000
	// MaxFlowTaskTimeoutMS bounds timeout_ms from above (24h).
	MaxFlowTaskTimeoutMS int64 = 86400000
)

// ConvergenceRule binds one convergence declaration to an actual back-edge.
// The orchestrator counts rounds and terminalizes as convergence_exceeded.
type ConvergenceRule struct {
	From      string `json:"from" yaml:"from"`
	To        string `json:"to" yaml:"to"`
	MaxRounds int    `json:"maxRounds" yaml:"max_rounds"`
}

// AcceptanceResult is the three-valued verdict vocabulary of a machine-checked
// acceptance condition. These three strings are the only source of truth for
// the vocabulary: Go constants, SQL values, the OpenAPI enum, and the frontend
// types all reference them. There is deliberately no "verified" value and no
// boolean pass: a condition that cannot be decided is unverified, never
// silently true.
type AcceptanceResult string

const (
	// AcceptanceHolds means every declared leaf was decided true.
	AcceptanceHolds AcceptanceResult = "holds"
	// AcceptanceDoesNotHold means at least one declared leaf was decided false.
	AcceptanceDoesNotHold AcceptanceResult = "does_not_hold"
	// AcceptanceUnverified means no leaf was decided false, but at least one
	// could not be decided (evidence unavailable, truncated, or timed out).
	AcceptanceUnverified AcceptanceResult = "unverified"
)

// AcceptanceResultFromVerdict reads the aggregate result out of a stored
// verdict document. It returns the empty result when the document is absent or
// unreadable, which the summary counts in Total only: a verdict that cannot be
// read is never folded into a bucket, and never into holds.
func AcceptanceResultFromVerdict(verdict json.RawMessage) AcceptanceResult {
	if len(verdict) == 0 {
		return ""
	}
	var payload struct {
		Result AcceptanceResult `json:"result"`
	}
	if err := json.Unmarshal(verdict, &payload); err != nil {
		return ""
	}
	return payload.Result
}

// AcceptanceSummary is the run-level projection of the per-node acceptance
// verdicts. It exists because FlowState has no completed_unverified state: a
// run whose tasks all read `completed` can still hold tasks that were merely
// never disproved.
//
// The counts cover ONLY nodes that declared an acceptance clause, so a run
// without acceptance has no summary at all instead of one that reads as
// "everything holds". Total is the number of declared nodes; a declared node
// without a verdict yet (never folded, or reset by a resume) counts in Total
// only.
type AcceptanceSummary struct {
	Total       int `json:"total"`
	Holds       int `json:"holds"`
	DoesNotHold int `json:"doesNotHold"`
	Unverified  int `json:"unverified"`
}

// AddDeclared records one node that declared an acceptance clause. result is
// that node's verdict, or empty when it has none yet. An unrecognised result is
// counted in Total only: the summary never turns an unknown value into holds.
func (s *AcceptanceSummary) AddDeclared(result AcceptanceResult) {
	s.Total++
	switch result {
	case AcceptanceHolds:
		s.Holds++
	case AcceptanceDoesNotHold:
		s.DoesNotHold++
	case AcceptanceUnverified:
		s.Unverified++
	}
}

// FlowAcceptance is one machine-checkable acceptance condition of a task. It is
// evaluated by the kernel after the task's child Run finishes; the child's own
// prose is never consulted. File leaves are decided against the workspace, and
// their paths are workspace-relative. artifact-published is decided against the
// managed artifact store instead: it names an artifact, never a path, and it
// reads the child's recorded submit_result.artifactRefs rather than the
// workspace. tests-passed is decided against the child's recorded shell
// executions: it names the command the child must have run, and nothing is
// executed at verification time.
type FlowAcceptance struct {
	// Artifact is the artifact NAME the task must have published. It is the
	// only operand of artifact-published and it is refused on every file leaf:
	// one clause is either about a path or about a published artifact. The name
	// is matched against the recorded reference exactly, the way column names
	// are: whitespace is significant, so nothing normalizes it behind the
	// author's back.
	Artifact string `json:"artifact,omitempty" yaml:"artifact,omitempty"`
	File     string `json:"file,omitempty"     yaml:"file,omitempty"`
	Check    string `json:"check"              yaml:"check"`
	// Command is the shell command tests-passed requires the child to have
	// executed. It is matched token-for-token against a recorded execution - never
	// by substring, never by "some successful call" - and a command containing
	// shell control syntax is refused at publish, because `pytest a.py || true`
	// would otherwise be satisfiable by a run that never passed. It is refused on
	// every other leaf, and it is never executed by the evaluator.
	Command string   `json:"command,omitempty"  yaml:"command,omitempty"`
	Columns []string `json:"columns,omitempty"  yaml:"columns,omitempty"`
}

// FlowTask is one task of a flow definition.
type FlowTask struct {
	Hero     string          `json:"hero,omitempty" yaml:"hero,omitempty"`
	Skills   []string        `json:"skills,omitempty" yaml:"skills,omitempty"`
	Goal     string          `json:"goal,omitempty" yaml:"goal,omitempty"`
	Depends  []string        `json:"depends,omitempty" yaml:"depends,omitempty"`
	Type     string          `json:"type,omitempty" yaml:"type,omitempty"`
	Command  string          `json:"command,omitempty" yaml:"command,omitempty"`
	FanOut   *FlowFanOut     `json:"fanOut,omitempty" yaml:"fan_out,omitempty"`
	Budget   *FlowTaskBudget `json:"budget,omitempty" yaml:"budget,omitempty"`
	Terminal *FlowTerminal   `json:"terminal,omitempty" yaml:"terminal,omitempty"`
	// Outputs declares the task's result contract: field name -> scalar port.
	// Publish validates consumer goal references against it and fold validates
	// the actual payload (per instance for fan_out). A task without Outputs
	// keeps the historical behavior: no schema, no fold check.
	Outputs map[string]FlowPort `json:"outputs,omitempty" yaml:"outputs,omitempty"`
	Next    map[string]string   `json:"next,omitempty" yaml:"next,omitempty"`
	// Route declares deterministic predicate branches on structured upstream
	// output: after this task completes, the first matching entry selects its
	// downstream target and every other target (with its dependents) is skipped.
	// Pure data evaluation, no code execution. Empty keeps the historical
	// behavior: no conditional edge.
	Route []FlowRouteEntry `json:"route,omitempty" yaml:"route,omitempty"`
	// Writes declares the workspace paths this task mutates (globs relative to
	// /workspace). Used to grant controlled parallelism between writers when
	// the flow enables parallelism.allow_disjoint_writers; an unset/empty
	// value means "whole workspace" (exclusive lane). Scheduling-only today;
	// the sandbox does not enforce the declared scope.
	Writes []string `json:"writes,omitempty" yaml:"writes,omitempty"`
	// Acceptance declares machine-checkable conditions on this task's
	// artifacts. Empty means the task has no acceptance clause and runs exactly
	// as before.
	Acceptance []FlowAcceptance `json:"acceptance,omitempty" yaml:"acceptance,omitempty"`
	// ContextMode selects what this task's child assignment carries beyond the
	// resolved goal. Empty and "isolated" are the same thing: today's handoff,
	// the goal plus the acceptance block and nothing about the upstream tasks.
	// "snapshot" appends a bounded, deterministic digest of the `depends`
	// tasks' recorded output_ref, framed as result data rather than
	// instructions. It selects a payload; it is not a context vocabulary of its
	// own (a child Run is always task_only).
	ContextMode string `json:"contextMode,omitempty" yaml:"context_mode,omitempty"`
	// ContextFrom names tasks whose recorded result this task's child should
	// read when that result exists: a context subscription, never a scheduling
	// prerequisite. It is only meaningful with ContextMode "snapshot" (publish
	// refuses it otherwise, because it would silently do nothing), and it is
	// deliberately absent from every scheduling computation - the ready set,
	// the entry-task count, cycle detection, TaskOrder and the dependency gate
	// read `Depends` only, so declaring a sibling's finding never reorders
	// dispatch and never invents a fake edge.
	//
	// publish refuses a reference that runs LATER than this task
	// (`context_from_downstream`: reachable FROM this task through `depends`),
	// because its result cannot exist yet. A reference that is merely unrelated
	// may also have no result when this task starts; it then contributes nothing
	// to the digest instead of being an error.
	ContextFrom []string `json:"contextFrom,omitempty" yaml:"context_from,omitempty"`
	// Retry re-dispatches this task after a retryable failure (a child Run that
	// ended failed or interrupted, or a task timeout). A verdict about the
	// product (acceptance_failed, report_contract_violation), a cancelled task
	// and a cancelled flow are never retried: re-running them without changing
	// the input hides the real problem.
	Retry *FlowTaskRetry `json:"retry,omitempty" yaml:"retry,omitempty"`
	// TimeoutMS is the wall-clock ceiling of ONE attempt, measured from dispatch
	// to settle. It is declared in snake_case in graph.yaml (timeout_ms) and
	// camelCase in JSON, matching the rest of the definition contract.
	TimeoutMS int64 `json:"timeoutMs,omitempty" yaml:"timeout_ms,omitempty"`
	// Optional marks a task whose failure does not fail the flow: the node still
	// records `failed` with its error code, the flow continues, and the
	// dependents of a failed-but-optional task are considered satisfied.
	//
	// Publish refuses two shapes where it cannot keep that promise: a terminal
	// task (it never fails, so the flag would be ignored) and a check gate that
	// declares `next` (a failed gate selects no branch, so both targets would
	// stay inactive). A task whose output a dependent's goal reads is refused
	// too (optional_output_referenced): a failed optional task has no output to
	// supply the dependent that promised to read it.
	Optional bool `json:"optional,omitempty" yaml:"optional,omitempty"`
}

// NormalizeContextRefs canonicalizes a contextFrom list the way the parser
// canonicalizes `depends`: trim, drop empties, sort, dedupe. Sorting is not a
// semantic choice, it is what makes the config digest and the rendered snapshot
// independent of the order the author typed.
func NormalizeContextRefs(refs []string) []string {
	if len(refs) == 0 {
		return nil
	}
	trimmed := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ref = strings.TrimSpace(ref); ref != "" {
			trimmed = append(trimmed, ref)
		}
	}
	if len(trimmed) == 0 {
		return nil
	}
	sort.Strings(trimmed)
	unique := trimmed[:1]
	for _, ref := range trimmed[1:] {
		if ref != unique[len(unique)-1] {
			unique = append(unique, ref)
		}
	}
	return unique
}

// UnmarshalYAML canonicalizes contextFrom while decoding a task node, so a
// parsed definition carries the same list regardless of authoring order - the
// same canonicalization `depends` gets from the parser's normalizer. It is done
// here rather than in the parser because the field is pure context metadata and
// every reader of the definition (digest, publish validation, run freeze) must
// see one ordering.
func (t *FlowTask) UnmarshalYAML(value *yaml.Node) error {
	type plain FlowTask
	var decoded plain
	if err := value.Decode(&decoded); err != nil {
		return err
	}
	*t = FlowTask(decoded)
	t.ContextFrom = NormalizeContextRefs(t.ContextFrom)
	return nil
}

// UnmarshalJSON canonicalizes contextFrom for the same reason: a definition that
// arrives as JSON (a Graph Builder proposal, a frozen version document) has to
// produce the same config digest as the same definition read from graph.yaml.
// Only ingestion is canonicalized; encoding emits whatever the value holds, so
// no existing JSON shape changes.
func (t *FlowTask) UnmarshalJSON(data []byte) error {
	type plain FlowTask
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*t = FlowTask(decoded)
	t.ContextFrom = NormalizeContextRefs(t.ContextFrom)
	return nil
}

// FlowTaskContextMode values. There are exactly two: the handing-off task
// either shows nothing of its upstream results, or a bounded digest of them.
const (
	FlowTaskContextIsolated = "isolated"
	FlowTaskContextSnapshot = "snapshot"
)

// DefaultFlowParallelismMax is the ready-set dispatch concurrency ceiling when
// the flow does not specify parallelism.max (decision 2026-08-07).
const DefaultFlowParallelismMax = 10

// MaxFlowParallelismMax bounds parallelism.max at publish time.
const MaxFlowParallelismMax = 16

// FlowParallelism controls ready-set parallel dispatch of independent tasks.
// Max defaults to 10; AllowDisjointWriters is opt-in and gates parallel
// mutation between tasks that declare pairwise-disjoint Writes scopes.
// Isolation is opt-in per-task workspace isolation; "" (default) keeps the
// shared canonical workspace, "worktree" runs each writer task in its own git
// linked worktree (git workspace + bwrap only). Isolation forces the exclusive
// writer lane, so AllowDisjointWriters has no effect while it is on: a workspace
// that cannot provision a worktree (non-git, none sandbox) then falls back to
// the exclusive canonical lane, not to parallel shared-workspace writes. A
// provisioning ERROR is fail-closed (the task fails), not a fallback. Stage 1
// isolates a single exclusive writer; parallel isolated writers are a later
// stage.
type FlowParallelism struct {
	Max                  int    `json:"max,omitempty" yaml:"max,omitempty"`
	AllowDisjointWriters bool   `json:"allowDisjointWriters,omitempty" yaml:"allow_disjoint_writers,omitempty"`
	Isolation            string `json:"isolation,omitempty" yaml:"isolation,omitempty"`
}

// FlowIsolationWorktree is the only supported parallelism.isolation value.
const FlowIsolationWorktree = "worktree"

// Infra-hold bounds. A task whose child failed on a delayable provider condition
// (rate limit, timeout, credential) is held and retried after a backoff rather
// than spending its product retry budget. Either bound exhausting fails the task.
//
// The defaults suit an attended session: half an hour is long enough to ride out a
// rate limit, short enough that a broken credential surfaces while someone is
// watching. An unattended Graph — an overnight run, a workflow waiting on a billing
// top-up — needs longer, so a flow may declare its own bounds.
const (
	DefaultFlowInfraHoldCount     = 8
	DefaultFlowInfraHoldWallClock = 30 * time.Minute
	// MaxFlowInfraHoldCount and MaxFlowInfraHoldWallClock bound the declaration at
	// publish. A hold is a delay, not a licence to wait forever: past a week the
	// condition is not transient and the task should fail with its reason intact.
	MaxFlowInfraHoldCount     = 64
	MaxFlowInfraHoldWallClock = 7 * 24 * time.Hour
)

// FlowInfraHold overrides how long a flow tolerates a delayable provider failure
// before failing the task. Both fields are optional; zero keeps the default.
// MaxWallClockMinutes is minutes rather than a duration string so the YAML stays a
// plain number, like every other budget knob.
type FlowInfraHold struct {
	MaxCount            int `json:"maxCount,omitempty" yaml:"max_count,omitempty"`
	MaxWallClockMinutes int `json:"maxWallClockMinutes,omitempty" yaml:"max_wall_clock_minutes,omitempty"`
}

// FlowDefinition is the parsed flow contract. It is the authoring unit; the
// store publishes immutable versions from it and computes a config digest over
// its canonical JSON form.
type FlowDefinition struct {
	SchemaVersion int    `json:"schemaVersion" yaml:"schemaVersion"`
	ID            string `json:"id" yaml:"id"`
	// Name is the catalog label. Optional; a Graph must carry one before it
	// publishes.
	Name        string              `json:"name,omitempty" yaml:"name,omitempty"`
	Version     int                 `json:"version,omitempty" yaml:"version,omitempty"`
	Description string              `json:"description,omitempty" yaml:"description,omitempty"`
	Inputs      map[string]FlowPort `json:"inputs,omitempty" yaml:"inputs,omitempty"`
	Outputs     map[string]FlowPort `json:"outputs,omitempty" yaml:"outputs,omitempty"`
	Budget      FlowBudget          `json:"budget" yaml:"budget"`
	Tasks       map[string]FlowTask `json:"tasks" yaml:"tasks"`
	Convergence []ConvergenceRule   `json:"convergence,omitempty" yaml:"convergence,omitempty"`
	// Parallelism controls ready-set parallel dispatch (defaults: max 10,
	// allowDisjointWriters false). Optional; nil means defaults.
	Parallelism *FlowParallelism `json:"parallelism,omitempty" yaml:"parallelism,omitempty"`
	// InfraHold overrides the bounded-hold caps for delayable provider failures.
	// Optional; nil keeps the defaults (8 holds / 30 minutes).
	InfraHold *FlowInfraHold `json:"infraHold,omitempty" yaml:"infra_hold,omitempty"`
	// UnknownTaskFields records the task-node YAML keys that the parser dropped
	// because the task struct does not know them (task -> keys, sorted).
	//
	// Parsing stays lenient on the read path so that revision loading and editor
	// loads keep working, including for definitions written by a newer Worker.
	// The publish validator rejects a definition with any recorded key, which is
	// where a typo such as `acceptence:` must fail instead of silently disabling
	// verification. It is json:"-"/yaml:"-" on purpose: it is derived from the
	// text, so it must never change the config digest or round-trip into an
	// exported definition.
	UnknownTaskFields map[string][]string `json:"-" yaml:"-"`
}

// EffectiveParallelismMax returns the ready-set dispatch concurrency ceiling:
// the declared flow value when parallelism is present and positive, else the
// default (10).
func (d *FlowDefinition) EffectiveParallelismMax() int {
	if d.Parallelism != nil && d.Parallelism.Max > 0 {
		return d.Parallelism.Max
	}
	return DefaultFlowParallelismMax
}

// DisjointWritersEnabled reports whether the flow opts into parallel mutation
// between tasks that declare pairwise-disjoint writes scopes. The writer lane
// additionally requires isolation to be off: WorktreeIsolationEnabled forces
// exclusivity regardless of this opt-in.
func (d *FlowDefinition) DisjointWritersEnabled() bool {
	return d.Parallelism != nil && d.Parallelism.AllowDisjointWriters
}

// WorktreeIsolationEnabled reports whether the flow opts into per-task git
// worktree isolation. It forces the exclusive writer lane. Runtime still gates
// provisioning on a git workspace + bwrap sandbox; when those do not hold the
// writer runs alone in the shared canonical workspace. A provisioning error is
// fail-closed, not a fallback.
func (d *FlowDefinition) WorktreeIsolationEnabled() bool {
	return d.Parallelism != nil && d.Parallelism.Isolation == FlowIsolationWorktree
}

// AgentFlowProfile is the stable identity of a flow definition.
type AgentFlowProfile struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Slug          string          `json:"slug"`
	SourceKind    string          `json:"sourceKind"`
	ProjectScope  *string         `json:"projectScope,omitempty"`
	SourceLocator string          `json:"sourceLocator,omitempty"`
	Lifecycle     string          `json:"lifecycleStatus"`
	LatestVersion int             `json:"latestVersion"`
	DraftJSON     json.RawMessage `json:"draft,omitempty"`
	DraftYAML     string          `json:"draftYaml,omitempty"`
	DraftRevision int             `json:"draftRevision"`
	CreatedAt     time.Time       `json:"createdAt"`
	UpdatedAt     time.Time       `json:"updatedAt"`
}

// AgentFlowVersion is an immutable published flow version.
type AgentFlowVersion struct {
	ID             string          `json:"id"`
	ProfileID      string          `json:"profileId"`
	Version        int             `json:"version"`
	ConfigDigest   string          `json:"configDigest"`
	DefinitionJSON json.RawMessage `json:"definition"`
	PublishedAt    time.Time       `json:"publishedAt"`
}

// ProjectAgentFlowBinding is the per-Project desired enablement of one version.
type ProjectAgentFlowBinding struct {
	ID             string    `json:"id"`
	ProjectID      string    `json:"projectId"`
	FlowVersionID  string    `json:"flowVersionId"`
	DesiredEnabled bool      `json:"desiredEnabled"`
	Revision       int       `json:"revision"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// RunAgentFlow is the meta-Run orchestration record. RunID is the anchor
// top-level agent run id so delegation children, events, and SSE all hang off
// one durable run identity.
type RunAgentFlow struct {
	RunID           string          `json:"runId"`
	SessionID       string          `json:"sessionId"`
	ProjectID       string          `json:"projectId"`
	FlowVersionID   string          `json:"flowVersionId"`
	ManifestDigest  string          `json:"manifestDigest"`
	State           FlowState       `json:"state"`
	TotalTokensUsed int64           `json:"totalTokensUsed"`
	TerminalReason  string          `json:"terminalReason,omitempty"`
	InputsJSON      json.RawMessage `json:"inputs,omitempty"`
	// Acceptance is the run-level projection of the task verdicts. It is nil
	// when no task of the run declared an acceptance clause, so a run without
	// acceptance is indistinguishable from before the feature existed.
	Acceptance *AcceptanceSummary `json:"acceptance,omitempty"`
	// ForkedFromRunID is the source meta-Run this run was forked from; empty when
	// the run was not forked. Lineage is display + provenance only: it never
	// participates in cancel propagation or usage settlement.
	ForkedFromRunID string `json:"forkedFromRunId,omitempty"`
	// ForkedFromTask is the task handle the fork replayed FROM (inclusive: that
	// task re-runs in the fork). Empty when the run was not forked.
	ForkedFromTask string `json:"forkedFromTask,omitempty"`
	// ForkReplayed reports that the fork point is inclusive (fromTask re-runs).
	// Derived: true exactly when the run was forked, never stored.
	ForkReplayed bool       `json:"forkReplayed,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
}

// FlowFanOutInstance is the durable state of one fan_out instance, indexed by
// instance ordinal in RunAgentFlowNode.FanOutInstances (the same order the
// aggregate uses). State reuses the FlowNodeState vocabulary subset
// {pending, running, completed, failed}; Attempt counts how many times this
// instance has been dispatched (1 on the first dispatch), so retry.max bounds
// each instance independently. OutputRef is the folded payload of a completed
// instance, kept so a retry of its siblings never re-runs or re-bills it.
type FlowFanOutInstance struct {
	State      FlowNodeState   `json:"state"`
	Attempt    int             `json:"attempt"`
	ChildRunID string          `json:"childRunId,omitempty"`
	OutputRef  json.RawMessage `json:"outputRef,omitempty"`
}

// RunAgentFlowNode is one task checkpoint. terminal_state + output_ref is the
// flow checkpoint: completed tasks are never replayed on resume.
type RunAgentFlowNode struct {
	RunID         string `json:"runId"`
	TaskIndex     int    `json:"taskIndex"`
	Handle        string `json:"handle"`
	HeroVersionID string `json:"heroVersionId,omitempty"`
	// SkillDigests is the bare task Skill ID list. It is kept for the public
	// Workers API shape (skillDigests: [id]); the digest-pinned view lives in
	// FrozenSkills, decoded from the same column.
	SkillDigests []string        `json:"skillDigests,omitempty"`
	GoalDigest   string          `json:"goalDigest,omitempty"`
	GoalText     string          `json:"goalText,omitempty"`
	BudgetJSON   json.RawMessage `json:"budget,omitempty"`
	// Acceptance is the acceptance specification frozen with the node at Run
	// start. It is frozen rather than re-read from the version at fold time so
	// a failed read can never silently skip verification (fail-open).
	Acceptance []FlowAcceptance `json:"acceptance,omitempty"`
	// AcceptanceVerdict is the machine-checked verdict of the frozen
	// specification, written in the same CAS as the checkpoint state. Empty
	// means "not declared, or cleared by a reset".
	AcceptanceVerdict json.RawMessage `json:"acceptanceVerdict,omitempty"`
	TerminalState     FlowNodeState   `json:"terminalState"`
	OutputRef         json.RawMessage `json:"outputRef,omitempty"`
	// Optional is the frozen `optional` declaration of the definition: a failed
	// optional node is a satisfied dependency, so its failure never blocks the
	// dependents and the flow can still complete.
	Optional bool `json:"optional,omitempty"`
	// Attempts is how many EXTRA attempts this node has already spent on a
	// retry. It is incremented in the same checkpoint CAS that re-dispatches the
	// node, so a resume never re-grants an attempt a previous run already spent.
	Attempts   int    `json:"attempts,omitempty"`
	ChildRunID string `json:"childRunId,omitempty"`
	// ChildRunIDs is the full set for fan_out tasks (parallel instances).
	ChildRunIDs []string `json:"childRunIds,omitempty"`
	// FanOutInstances is the per-instance durable state for fan_out tasks,
	// indexed by instance ordinal. Empty for non-fan_out nodes. It lets a retry
	// (or a resume) re-dispatch only the failed instances and keep the completed
	// ones' results and usage.
	FanOutInstances []FlowFanOutInstance `json:"fanOutInstances,omitempty"`
	ErrorCode       string               `json:"errorCode,omitempty"`
	// ResumeAt gates dispatch of an infrastructure-held node: while it is in the
	// future the node stays pending but is not ready, so the flow delays the
	// re-dispatch instead of spending a retry attempt on a provider rate-limit or
	// credential failure. nil means "not held".
	ResumeAt *time.Time `json:"resumeAt,omitempty"`
	// HoldReason is the infra kind of the most recent hold (rate_limited /
	// auth_required); empty when the node never held.
	HoldReason string `json:"holdReason,omitempty"`
	// HoldCount is how many infrastructure holds this node has taken. It bounds
	// the delay independently of the retry budget: a node that keeps hitting the
	// same provider failure fails with infra_hold_exhausted instead of holding
	// forever.
	HoldCount int `json:"holdCount,omitempty"`
	// HoldStartedAt is the wall-clock instant of the first hold, the baseline of
	// the hold wall-clock cap. Internal (json:"-"): the public surface reports
	// resumeAt/holdReason/holdCount, not the cap baseline.
	HoldStartedAt *time.Time `json:"-"`
	CreatedAt     time.Time  `json:"createdAt"`
	FinishedAt    *time.Time `json:"finishedAt,omitempty"`
	// ReadOnly is the frozen concurrency class: true = hero cannot mutate the
	// workspace (may run in parallel with other readers); false = writer
	// (mutation lane, or disjoint-writes lane when the flow opts in).
	ReadOnly bool `json:"readOnly,omitempty"`
	// Writes are the frozen declared writes scopes (globs relative to
	// /workspace); empty means "whole workspace" (exclusive lane).
	Writes []string `json:"writes,omitempty"`
	// HeroDefinitionJSON is the full resolved HeroDefinition frozen at Run
	// start (global revision, graph-local hero, or inline task hero). It is
	// used to materialize child Runs without re-reading mutable files.
	HeroDefinitionJSON json.RawMessage `json:"heroDefinition,omitempty"`
	// FrozenSkills carries the task-level additive Skills with the content
	// digest frozen at Run start. It is internal (json:"-"): the public API
	// keeps exposing the Skill ID list through SkillDigests.
	FrozenSkills FrozenSkillRefs `json:"-"`
	// Worktree is the isolated linked-worktree assignment of a writer task
	// (parallelism.isolation=worktree). nil means the task runs in the shared
	// canonical workspace. It is an execution fact recorded at dispatch, not a
	// frozen declaration: settlement merges Branch back and recovery reconciles
	// Root after a crash.
	Worktree *FlowWorktree `json:"worktree,omitempty"`
}

// FlowWorktree is one writer task's linked-worktree execution fact. Root is the
// canonical absolute worktree directory the child's Jail binds; Branch is the
// worker-namespaced branch (ennote/<flowID>/<handle>/task) checked out there;
// BaseCommit is the canonical HEAD the worktree was rooted at. The same fact is
// carried to the child on its delegation item so the executor can swap the
// workspace root without re-deriving it.
type FlowWorktree struct {
	Root       string `json:"root"`
	Branch     string `json:"branch"`
	BaseCommit string `json:"baseCommit"`
}

// FlowRunOutput is the folded flow output: the outputs port values plus the
// per-task checkpoint map (output_ref for each completed task).
type FlowRunOutput struct {
	Outputs    map[string]any             `json:"outputs"`
	TaskOutput map[string]json.RawMessage `json:"taskOutput"`
}
