# Graph orchestration

A task that fits in one conversation belongs in chat. A long task with steps, dependencies and
re-runs belongs in a **Graph**: a task graph that says what depends on what, what may run in
parallel, what the budget is, and what counts as done. The on-disk authoring format is a single
`agents/graphs/<id>/graph.yaml` holding a `FlowDefinition`.

A Graph is resumable. A crash, a machine reboot or a cancel does not throw away work that has
already left the graph.

## What it is made of

```
FlowDefinition (declarative task DAG)
   ↓ publish
AgentFlowVersion (immutable revision: heroes, skills, models, permissions frozen)
   ↓ enable on a Project, then start
Anchor Run (the meta-Run: orchestration only, never calls a Provider)
   ↓ one per task
child Runs (the layer that does the work, with their own budget, approvals and output contract)
```

Three consequences:

- **Orchestration and execution are separate**: the meta-Run is a state machine, so it can be tested
  and reasoned about on its own
- **Every task is its own child Run**: approvals, budget, failure and cancellation are recorded per
  task, so a problem points at a task rather than "the run"
- **Versions are immutable**: which definition, which hero, which model and permissions produced a
  given run stays answerable

## Defining a Graph

```yaml
schemaVersion: 1
id: qc-review
description: quality-check a batch of samples and summarise
budget:
  max_total_tokens: 400000         # required; publish rejects a missing value

inputs:
  samples: { type: path, required: true }
outputs:
  report: { type: artifact }

tasks:
  inspect:
    hero: explorer@3               # hero references carry a version
    skills: [bio-workspace]
    goal: read {{samples}} and list samples with QC metrics
    depends: []

  stats:
    hero: analyst@2
    goal: compute per-sample QC metrics
    depends: [inspect]

  gate:                            # check task: a deterministic command
    type: check
    command: "python -m qc --fail-on low-quality"
    depends: [stats]

  report:
    hero: writer@1
    goal: summarise into a report
    depends: [stats]               # same layer as gate, may run in parallel
    next:
      pass: done
      fail: retry

  retry:
    hero: analyst@2
    goal: repair low-quality samples and recompute
    depends: [gate]

  done:
    type: terminal
    terminal: { status: success, output: report }
```

### Who produces an output port

`outputs` declares **ports**, not tasks. Every port must have a determinable producer, checked at
publish:

| Form | Meaning |
|---|---|
| `outputs: {report: {type: artifact, from: writer}}` | `writer`'s output fills `report`, explicitly |
| `outputs: {report: {type: artifact}}` with a task named `report` | the port name is the task name; no `from` needed |
| a terminal with exactly one dependency | that sole dependency is the producer (unambiguous) |
| a terminal with several dependencies and no declaration | **publish is refused**: it no longer guesses the first one |

Only a hero task can produce a port — a check task submits a verdict and a terminal runs no child, so
neither has an output. Pointing a port at either is refused at publish rather than failing when the
flow completes.

**Branch flows**: the same port is produced by a different task on each branch, so declare it on the
**terminal**:

```yaml
tasks:
  acceptPass:
    terminal: { status: success, output: report, from: passWork }
    depends: [passWork]
  acceptFail:
    terminal: { status: success, output: report, from: failWork }
    depends: [failWork]
```

**Unproduced means absent**: a flow can still complete after an `optional` task failed, and that
task's port is then **absent** — never filled from another task's output. Absent is honest;
substituted is not.

### Task fields

| Field | Meaning |
|---|---|
| `hero` | `hero@version`, resolved at publish time; an unresolvable reference fails the publish |
| `skills` | skills available to this task |
| `goal` | the objective handed to the child Run |
| `depends` | upstream tasks; drives readiness order |
| `type` | `hero` (default, spawns a child Run) / `check` (deterministic command gate) / plus a `terminal` endpoint |
| `command` | `check` only: the command to run, through the same policy gate and approvals as a tool call |
| `fanOut` | read-only parallel expansion, `min`/`max` instances, outputs aggregated in order |
| `budget` | overrides this task's token ceiling |
| `next` | `check` only: verdict routing (`pass`/`fail` → task name); shares one branch substrate with `route` |
| `route` | hero only: declarative predicate edges on structured output (first match wins, plus a fallback); see below |
| `terminal` | endpoint task: no child Run, completes the flow as `success` |
| `writes` | declares which workspace paths this task mutates (globs). **Scheduling only**, see below |

### Fan-out over a list

`fan_out` expands one task into parallel instances. With `over`, the instance count is the
length of a frozen list input — not `min`/`max` clamped onto it:

```yaml
inputs:
  samples: {type: list, items: string}
tasks:
  scan:
    hero: reader@1
    goal: "scan {item}"
    fan_out: {min: 0, max: 8, over: samples}
```

- `over` must name a `list` input. The count is the list length; a length outside
  `[min, max]` fails the node (`fan_out_count_out_of_range`) rather than truncating or padding.
- `min: 0` with an empty or absent list completes with zero instances and an empty aggregate;
  the dependents still run. `min: 0` is only meaningful with `over`.
- `{item}` binds each instance to its own element, in list order. The node records the
  unexpanded template; each instance's resolved goal lives on its own child Run, and the
  aggregate keeps the list order. `{item}` is only legal on a `fan_out` task with `over`.

Object elements carry a publish-time field contract. Declare `items: object` plus `item_fields`
(every field a scalar), then bind `{item.field}` per instance:

```yaml
inputs:
  samples:
    type: list
    items: object
    item_fields: {path: {type: string}, size: {type: int}}
tasks:
  scan:
    hero: reader@1
    goal: "scan {item.path} ({item.size} bytes)"
    fan_out: {min: 0, max: 8, over: samples}
```

The declared fields are a floor, not a ceiling: each element must carry them with matching
types, extra fields are allowed. `{item.field}` is checked at publish — an undeclared first
segment fails (`fan_out_item_field_unknown`); deeper paths and numeric indices keep runtime
resolution. A scalar list still binds bare `{item}`; an object element without `item_fields`
fails publish (`item_fields_required`).

### Branching: check gates and conditional edges

A graph branches two ways, and both run on **one branch substrate**:

- **Check gate** (`type: check` + `command` + `next`): a deterministic command runs through the
  same policy gate and approvals as a tool call. Its verdict selects `next.pass` or `next.fail`;
  a gate that is denied or fails execution settles `failed` and selects **no** branch.
- **Conditional edge** (`route` on a hero task): pure data evaluation over a producer's structured
  output — `op ∈ {eq, neq, contains, regex, gt, lt}`, first matching entry wins, an entry with no
  `when` is the fallback (exactly one required). No code is executed; regex is RE2 with a 512-byte
  pattern ceiling. There is no `status` operand: completion-status branching is the check gate's job.

The shared substrate means the two behave alike where it matters: an unresolved gate/router keeps
every target inactive; the selected target runs and every other target **and its dependents** are
cascade-skipped; two terminals separated by a branch are mutually exclusive at publish. The difference
is only how the branch is chosen — a check by its command verdict, a route by a predicate. `next` is
meaningful on a check task only, `route` on a hero task only (publish refuses `route` on check/terminal).

### Convergence and parallelism

```yaml
convergence:
  - { from: retry, to: stats, max_rounds: 3 }   # back-edge plus a round ceiling

parallelism:
  max: 6                     # ready-set dispatch ceiling: default 10, at most 16 at publish time
  allow_disjoint_writers: true
  isolation: worktree        # opt-in: per-task git worktree (git workspace + bwrap only); see below
```

Exceeding `max_rounds` terminalises the flow as `convergence_exceeded` — it never retries forever.

!!! warning "`writes` is scheduling, not a sandbox boundary"
    `writes` decides whether two writing tasks may run in parallel (with `allow_disjoint_writers`,
    they must be pairwise disjoint) and records the merge expectation. **It does not isolate files.**
    Never use `writes` as a substitute for permission control.

    A task without `writes` is treated as "the whole workspace" and takes an exclusive lane.

!!! warning "Worktree isolation commits to your git history (opt-in)"
    `parallelism.isolation: worktree` is opt-in. With it on, each writing task runs in its own git
    worktree on a branch `ennote/<run>/<task>/task`, and on success Ennote **merges that branch into
    your canonical workspace's current HEAD** — creating real commits in your repository. It applies
    only to a git workspace under the `bwrap` sandbox. Writers still run one at a time (a single
    exclusive writer lane), so each merge lands on top of the previous writer's result.

    Residual risks you accept by opting in:

    - The worktree shares the canonical `.git/objects` store, which stays writable. Isolation is a
      scheduling and merge convenience, **not a security confinement**; `writes` globs are not
      enforced at runtime.
    - A non-git workspace, the `none` sandbox, or leaving isolation off falls back to today's
      exclusive canonical lane — **no** worktree and **no** isolation. Ennote does not pretend
      otherwise.

## States

| Level | States |
|---|---|
| Flow (meta-Run) | `pending` → `running` → `completed` / `failed` / `cancelled` / `convergence_exceeded` / `budget_exceeded` |
| Task (node) | `pending` → `running` → `completed` / `failed` / `blocked` / `cancelled` / `interrupted` |

A task is a checkpoint: it is written when the node completes, so a resume never replays finished work.

## Budget

- **The Graph's `max_total_tokens` is mandatory**; publish rejects a missing value
- A task's `budget.tokens` can tighten one task's ceiling; without it the Hero's
  `budgetCeiling.maxTotalTokens` applies
- Crossing the Graph budget terminalises as `budget_exceeded` and stops unfinished tasks
- **This is a post-hoc check, not a dispatch gate**: the budget is compared after a task settles, so a
  parallel batch can overshoot the total while in flight. Each child Run is still hard-bounded before
  every model call by its own ceiling, so the overshoot is bounded by how many are in flight
- **The publish pre-check reports a worst-case estimate** (advisory, never blocks): each task's ceiling
  × (1+`retry.max`) × its `fan_out` bound × its convergence round bound, summed. It is a pessimistic
  upper bound rarely reached in practice; what it catches is a declared total smaller than the sum of
  the ceilings it authorises
- Budget is counted per run: a fork (a new run replayed from a terminal run's checkpoint) counts
  only its own spend and does not inherit the source run's already-used tokens. The Inspector shows
  the copied ancestors' spend separately as inherited usage; if the source run can no longer be read,
  that inherited usage is shown as unavailable, not as zero.

## Creating and maintaining in the UI

Settings → Graph offers three starting points under "Create Graph":

| Starting point | What you get |
|---|---|
| Let Builder generate | An empty Graph first; the Builder then drafts Tasks in the editor from your description |
| Create from blank | An empty Graph you fill in yourself |
| Create from template | The template's Task DAG lands in the draft, each Task with its own local Hero |

Two templates ship: **QC review** (inspect samples → stats and audit in parallel → report) and
**Research brief** (gather sources → synthesize findings → write a brief). Expanding a template's
details shows the Tasks it will create, their dependencies and the default budget before you commit
to it. Both templates and the Builder require an available model first.

The Builder's proposal card lists the Hero, goal and dependencies it proposes, and the goal and
dependencies are editable. The order matters: the Worker merges the proposal first, then your edit
is applied on top of the **full merged Task** — so an edit never drops a field the merge kept.
Hand edits you make in the editor after Apply are naturally visible to the Builder on its next turn,
because it re-reads the draft from disk every turn.

### Publish pre-check

The editor header always shows a publish verdict: "Ready to publish", or "Publish will fail until:"
followed by the specific `code: message`. It runs exactly the validation publish runs
(`GET /v1/graphs/{graphID}/publish-check`), but it is **a report, not a gate** — it never disables the
Publish button. It fires 500ms after the draft settles, not on every keystroke.

### Archive and delete

- **Archive** moves the Graph into the `.archive` directory. That name starts with a dot, which the
  legal character set for a Graph id rejects, so listing, resolution and revision reads cannot reach
  it — an archived Graph is unreachable from new Runs and from binding resolution by construction.
- **Restore** moves it back into the current list.
- **Permanent delete** only works on an **archived** Graph; deleting one that is not archived returns
  `graph_not_archived`. It cannot be undone: the Graph directory and every published revision are removed.
- Delete is refused while any Project binding still references the Graph (`graph_delete_blocked`);
  the error lists those Projects.
- Runs that already started keep their frozen definition, so neither archiving nor deleting costs a
  running or finished Run its traceability.

## Publish and enable

A definition is a draft until two steps complete:

```bash
# 1. publish an immutable revision (runs the real validator)
POST /v1/graphs/{graphID}/publish

# 2. enable it on a Project (explicit; never automatic)
PUT /v1/projects/{projectID}/graph-bindings/{graphID}
```

Publishing fails loudly on: an unresolvable `hero@version`, an unknown skill, malformed
`check`/`fanOut`/`terminal`/`next` structure, an out-of-range parallelism value, or a back-edge without
a round ceiling.

A Graph installed from an Agent Pack is also a **draft**: the installer never publishes and never
enables.

## Running and recovering

- Start it from `/graphs`, or let the model request it inside a Session
- The meta-Run shows up in the Session; open it to see every task's state and output
- Background runs do not block your composer

Recovery semantics:

- After a restart the service scans every non-terminal Graph run for the session and resumes it
  (`RecoverSession`)
- Resume continues only unfinished nodes; completed checkpoints are not replayed
- Cancelling writes a `cancel_requested` flag that the orchestrator observes at node boundaries, so an
  executing child Run is not torn apart
- A fork request may carry an `Idempotency-Key` header: retrying with the same key returns the
  original fork instead of creating a duplicate; reusing the key with a different `fromTask` is
  rejected. Without the header, concurrent forks stay independent

### After a provider cutoff: top up and resume, or switch models and fork (keeping only unchanged work)

When a provider fails on a rate limit, timeout, authentication or unavailable credential, that is not
a verdict on the task's product, so the node is **held** (still pending, but not dispatchable until
`resume_at`) and retried after a backoff **without spending the product retry budget**.
`auth_required` raises an actionable Attention item.

The hold is bounded: by default **8 holds or 30 minutes**, whichever comes first, after which the task
fails with `infra_hold_exhausted`. That default suits an attended session. An unattended Graph — an
overnight run, a workflow waiting on a billing top-up — can declare its own:

```yaml
infra_hold:
  max_count: 20                  # 0 or absent = default 8, ceiling 64
  max_wall_clock_minutes: 480    # 0 or absent = default 30, ceiling 10080 (7 days)
```

**After topping up**: even if the hold exhausted and the flow failed, `resume` still works — it accepts
a failed state, does not replay completed checkpoints, and continues only the unfinished nodes.

**After switching models: partial continuation, not lossless.** Resume does not re-resolve
configuration, so switching models goes through a fork: change the Hero's model, publish a new Hero
revision, publish a new Graph revision, then fork onto that revision.

```bash
# First see what would be kept and what would re-run (read-only: no run, no spend)
GET /v1/sessions/{sessionID}/graph-runs/{runID}/fork-preview?fromTask=report&toRevision=v000002

# Then fork, once you agree
POST /v1/sessions/{sessionID}/graph-runs/{runID}/fork
{"fromTask": "report", "toRevision": "v000002"}
```

**The carry rule is "execution identity unchanged"**: Hero revision, the frozen Hero definition
(**including its model binding**), pinned Skill content, resolved goal, budget, acceptance clauses,
scheduler class and fan-out instance count. All equal carries the checkpoint; any difference re-runs it.

So **switching models re-runs every task using that Hero**. If the whole graph shares one Hero, nothing
is kept. This is partial continuation, not lossless model switching — the preview tells you exactly
what re-runs and why.

When equality cannot be established the task re-runs: re-running costs tokens, carrying wrong
provenance is not recoverable.

vars/inputs overrides are still refused: an ancestor's goal was resolved against the frozen inputs, and
changing them while inheriting its completed state would break the audit chain the fork preserves. The
target's task set wins (tasks may be added or dropped), matched by handle. One `Idempotency-Key` is bound
to (source run, fromTask, target revision); reusing it against a different target is refused.

## Reading a run

| Question | Where |
|---|---|
| Which tasks are done, running, blocked | the [Run Monitor](monitoring.md): Graph run list plus Run Inspector |
| Why did this task fail | open its child Run: event stream, tool calls, approvals |
| How many tokens were spent | Graph total, plus per-child usage |
| Why did a check gate fail | the check task's outcome and its approval record |

## Common failures

| Symptom | Cause |
|---|---|
| Publish fails: `hero@version` cannot be resolved | the hero was never published, or the version is wrong |
| The run button does nothing | the Graph is still a draft, or the Project has no GraphBinding |
| Stuck in `pending` | a dependency cycle, or a failed dependency with no `next` fallback |
| `convergence_exceeded` | the back-edge ceiling is too low, or the repair task never changes its input |
| `budget_exceeded` | the Graph budget is too small, or a `fanOut` expanded too far |
| Two writing tasks never run in parallel | `allow_disjoint_writers` is off, or their `writes` overlap |
