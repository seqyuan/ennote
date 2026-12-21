# Run monitoring

Run state has two surfaces: the **Run Monitor** in the right panel for detail, and the **mini status
bar** in the top bar for a glance. Both read the same Worker facts; neither opens a second progress
channel.

## The Run Monitor channel

The "Run Monitor" tab in the right panel, top to bottom:

1. **Summary** — session, current Run, status, permission mode.
2. **Graph run list** — this session's Agent Flow runs, newest first, each card expandable to Task progress.
3. **Run Inspector** — the inspected Run's frozen context: prompt composition, MCP, transcript.

The default inspection target is the current host/hero Run, so an ordinary conversation with no Graph
still shows its frozen context here. Clicking a node in a Graph run switches the Inspector to that
node's **child Run** — progress and context on one screen, no tab switching.

Expanding a run card aggregates its **Outputs**: collected from each dispatch's
`submit_result.artifactRefs`, deduplicated and covering every fan-out instance. Clicking an output
previews it in the inspector lane.

This surface adds no backend endpoint; it reuses the existing graph-runs and run inspector reads.

## The mini status bar

A one-line chip in the top bar, after the branch control. Segments appear conditionally:

- The **addressed Hero** as `@handle`; the segment is absent when no Hero is addressed.
- The **run status**, rendered through the copy layer (for example "idle").
- A **pending count** badge, only when something is pending.

Clicking the chip opens the right panel and lands on the Run Monitor — glance, click, detail. The
pending badge is a count hint: clicking it also opens the Run Monitor. The cross-session pending
**list** lives in the Attention panel.

**Hide and restore**: ⌘⇧S (macOS) / Ctrl+Shift+S (Windows, Linux) toggles it. When hidden, a restore
button stays in its place, so it can be brought back without the shortcut. The preference persists
per Project and survives a reload.

It stays visible when the right panel is closed — that is the point: a glance at run state without
reopening the panel.

## What each surface owns

| Surface | Owns |
|---|---|
| Composer status line | Prompt expansion, configuration hints |
| Mini status bar | Run state at a glance, plus drill-down |
| Run Monitor channel | Run progress detail, frozen context, outputs |
| Delegation strip | Background delegation detail and the addressed Hero |
| Attention panel | The cross-session pending list |

## Boundaries

- The mini status bar does **not** show a Graph's `done/total` progress and makes no request for it;
  open the Run Monitor for progress.
- Its run status comes from the current Run, not from an aggregate over a Graph.