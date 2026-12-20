import { describe, expect, it } from "vitest";

import { applyOps, diffTaskIDs, mergeProposalEdit, mergeQueuedOp, opToBody, removalNotice, sameTarget, type QueuedOp } from "@/lib/graph-ops";
import type { FlowDefinition, FlowTask } from "@/components/graphs/types";
import { translate } from "../../lib/messages";

const t = (key: string, params?: Record<string, string | number>) => translate("en", key, params);

function definition(tasks: Record<string, FlowTask> = {}): FlowDefinition {
  return {
    schemaVersion: 1,
    id: "rna-seq",
    name: "RNA-seq",
    budget: { maxTotalTokens: 120000 },
    tasks,
  };
}

const producer: FlowTask = { hero: "local/align", goal: "Align reads" };

describe("applyOps", () => {
  it("returns the same object when there is nothing to replay", () => {
    const start = definition({ producer });
    expect(applyOps(start, [])).toBe(start);
  });

  it("returns the same object when every op is already satisfied", () => {
    const start = definition({ producer });
    const ops: QueuedOp[] = [
      { graphId: "rna-seq", kind: "name", value: "RNA-seq" },
      { graphId: "rna-seq", kind: "task", id: "missing", value: null },
    ];
    expect(applyOps(start, ops)).toBe(start);
  });

  it("applies a name change", () => {
    const next = applyOps(definition(), [{ graphId: "rna-seq", kind: "name", value: "Renamed" }]);
    expect(next.name).toBe("Renamed");
    expect(next.tasks).toEqual({});
  });

  it("applies a parallelism change", () => {
    const next = applyOps(definition(), [
      { graphId: "rna-seq", kind: "parallelism", value: { max: 6, isolation: "worktree" } },
    ]);
    expect(next.parallelism).toEqual({ max: 6, isolation: "worktree" });
  });

  it("returns the same object when the parallelism op is already satisfied", () => {
    const start = { ...definition(), parallelism: { max: 6, isolation: "worktree" as const } };
    expect(applyOps(start, [
      { graphId: "rna-seq", kind: "parallelism", value: { max: 6, isolation: "worktree" } },
    ])).toBe(start);
  });

  it("applies a goal edit", () => {
    const next = applyOps(definition({ producer }), [
      { graphId: "rna-seq", kind: "task", id: "producer", value: { ...producer, goal: "Align fastq" } },
    ]);
    expect(next.tasks.producer.goal).toBe("Align fastq");
  });

  it("adds a task without touching its siblings", () => {
    const start = definition({ producer });
    const next = applyOps(start, [
      { graphId: "rna-seq", kind: "task", id: "reviewer", value: { hero: "global/reviewer", goal: "Review" } },
    ]);
    expect(Object.keys(next.tasks).sort()).toEqual(["producer", "reviewer"]);
    expect(next.tasks.producer).toBe(start.tasks.producer);
  });

  it("replaces a task when two ops target it", () => {
    const next = applyOps(definition({ producer }), [
      { graphId: "rna-seq", kind: "task", id: "producer", value: { ...producer, goal: "first" } },
      { graphId: "rna-seq", kind: "task", id: "producer", value: { ...producer, goal: "second" } },
    ]);
    expect(next.tasks.producer.goal).toBe("second");
  });

  it("deletes a task and prunes it from the other tasks' depends", () => {
    const next = applyOps(
      definition({
        producer,
        reviewer: { hero: "global/reviewer", goal: "Review", depends: ["producer", "gate"] },
        gate: { type: "check", command: "true", depends: ["producer"] },
      }),
      [{ graphId: "rna-seq", kind: "task", id: "producer", value: null }],
    );
    expect(Object.keys(next.tasks).sort()).toEqual(["gate", "reviewer"]);
    expect(next.tasks.reviewer.depends).toEqual(["gate"]);
    expect(next.tasks.gate.depends).toEqual([]);
  });

  it("does not mutate the definition it was given", () => {
    const start = definition({ producer, reviewer: { hero: "global/reviewer", depends: ["producer"] } });
    const before = JSON.parse(JSON.stringify(start));
    applyOps(start, [
      { graphId: "rna-seq", kind: "name", value: "Renamed" },
      { graphId: "rna-seq", kind: "task", id: "producer", value: null },
    ]);
    expect(start).toEqual(before);
    expect(start.tasks.reviewer.depends).toEqual(["producer"]);
  });
});

describe("opToBody", () => {
  it("sends a task without a Hero payload when there is no creation intent", () => {
    const body = opToBody({ graphId: "rna-seq", kind: "task", id: "producer", value: producer });
    expect(body).toEqual({ task: { id: "producer", value: producer } });
  });

  it("carries the Hero document on the op that creates it", () => {
    const localHero = { handle: "producer", name: "Producer" };
    const body = opToBody({ graphId: "rna-seq", kind: "task", id: "producer", value: producer, localHero });
    expect(body).toEqual({ task: { id: "producer", value: producer }, localHero });
  });

  it("drops the Hero payload from a delete", () => {
    const body = opToBody({
      graphId: "rna-seq",
      kind: "task",
      id: "producer",
      value: null,
      localHero: { handle: "producer" },
    });
    expect(body).toEqual({ task: { id: "producer", value: null } });
  });

  it("maps the name and description singletons", () => {
    expect(opToBody({ graphId: "rna-seq", kind: "name", value: "n" })).toEqual({ name: "n" });
    expect(opToBody({ graphId: "rna-seq", kind: "description", value: "d" })).toEqual({ description: "d" });
  });

  it("maps the parallelism singleton", () => {
    expect(opToBody({ graphId: "rna-seq", kind: "parallelism", value: { max: 6, isolation: "worktree" } }))
      .toEqual({ parallelism: { max: 6, isolation: "worktree" } });
  });
});

describe("sameTarget", () => {
  it("never conflates the name and description singletons", () => {
    expect(sameTarget({ graphId: "g", kind: "name", value: "a" }, { graphId: "g", kind: "description", value: "a" }))
      .toBe(false);
  });

  it("separates different tasks", () => {
    expect(sameTarget(
      { graphId: "g", kind: "task", id: "a", value: producer },
      { graphId: "g", kind: "task", id: "b", value: producer },
    )).toBe(false);
  });

  it("matches the same task and the same singleton", () => {
    expect(sameTarget(
      { graphId: "g", kind: "task", id: "a", value: producer },
      { graphId: "g", kind: "task", id: "a", value: null },
    )).toBe(true);
    expect(sameTarget({ graphId: "g", kind: "name", value: "x" }, { graphId: "g", kind: "name", value: "y" }))
      .toBe(true);
  });

  it("matches two parallelism ops and never conflates them with name", () => {
    expect(sameTarget(
      { graphId: "g", kind: "parallelism", value: { max: 6 } },
      { graphId: "g", kind: "parallelism", value: { max: 8 } },
    )).toBe(true);
    expect(sameTarget(
      { graphId: "g", kind: "parallelism", value: { max: 6 } },
      { graphId: "g", kind: "name", value: "x" },
    )).toBe(false);
  });
});

// The four rows of plan v3 §2.2: the Hero creation intent survives later field
// edits, and a delete never inherits it.
describe("mergeQueuedOp", () => {
  const localHero = { handle: "producer" };

  it("keeps the Hero payload when a later edit overwrites the creating op", () => {
    const merged = mergeQueuedOp(
      { graphId: "g", kind: "task", id: "producer", value: producer, localHero },
      { graphId: "g", kind: "task", id: "producer", value: { ...producer, goal: "edited" } },
    );
    expect(merged).toMatchObject({ localHero, value: { goal: "edited" } });
  });

  it("does not inherit the Hero payload on a delete", () => {
    const merged = mergeQueuedOp(
      { graphId: "g", kind: "task", id: "producer", value: producer, localHero },
      { graphId: "g", kind: "task", id: "producer", value: null },
    );
    expect(merged).toEqual({ graphId: "g", kind: "task", id: "producer", value: null });
  });

  it("leaves a task op alone when the prior op was a different kind", () => {
    const next: QueuedOp = { graphId: "g", kind: "task", id: "producer", value: producer };
    expect(mergeQueuedOp({ graphId: "g", kind: "name", value: "x" }, next)).toBe(next);
  });

  it("prefers the incoming Hero payload over the prior one", () => {
    const merged = mergeQueuedOp(
      { graphId: "g", kind: "task", id: "producer", value: producer, localHero },
      { graphId: "g", kind: "task", id: "producer", value: producer, localHero: { handle: "other" } },
    );
    expect(merged).toMatchObject({ localHero: { handle: "other" } });
  });
});

describe("removalNotice", () => {
  it("says published versions are unaffected when nothing depends on the task", () => {
    expect(removalNotice(definition({ producer }), "producer", t))
      .toContain("Published versions are unaffected.");
  });

  it("names the Tasks whose depends the deletion prunes", () => {
    const notice = removalNotice(definition({
      producer,
      reviewer: { hero: "global/reviewer", depends: ["producer"] },
    }), "producer", t);
    expect(notice).toContain("“reviewer”");
    expect(notice).toContain("removes it from the dependencies");
  });

  it("summarises a long dependant list instead of listing every id", () => {
    const tasks: Record<string, FlowTask> = { producer };
    for (const id of ["a1", "a2", "a3", "a4", "a5"]) tasks[id] = { hero: "global/x", depends: ["producer"] };
    expect(removalNotice(definition(tasks), "producer", t)).toContain("and 2 more");
  });
});

describe("diffTaskIDs", () => {
  it("reports added, removed and edited Tasks, sorted", () => {
    const mine = definition({ producer, reviewer: { hero: "global/r", goal: "mine" } });
    const disk = definition({ producer: { ...producer, goal: "theirs" }, gate: { type: "check", command: "true" } });
    expect(diffTaskIDs(mine, disk)).toEqual(["gate", "producer", "reviewer"]);
  });

  it("reports nothing when the two definitions agree", () => {
    expect(diffTaskIDs(definition({ producer }), definition({ producer }))).toEqual([]);
    expect(diffTaskIDs(null, definition({ producer }))).toEqual(["producer"]);
  });
});

describe("mergeProposalEdit", () => {
  const base: FlowTask = {
    hero: "local/inspect", goal: "proposed goal", depends: ["upstream"],
    skills: ["bio-workspace"], writes: ["data/**"],
  };

  it("overrides goal and depends while keeping every other field", () => {
    const merged = mergeProposalEdit(base, { goal: "edited goal", depends: ["a", "b"] });
    expect(merged.goal).toBe("edited goal");
    expect(merged.depends).toEqual(["a", "b"]);
    expect(merged.hero).toBe("local/inspect");
    expect(merged.skills).toEqual(["bio-workspace"]);
    expect(merged.writes).toEqual(["data/**"]);
  });

  it("keeps the base value for a field the edit leaves undefined", () => {
    const merged = mergeProposalEdit(base, { goal: "only goal" });
    expect(merged.goal).toBe("only goal");
    expect(merged.depends).toEqual(["upstream"]);
  });

  it("treats an empty goal as a deliberate clear, not a missing edit", () => {
    expect(mergeProposalEdit(base, { goal: "" }).goal).toBe("");
  });

  it("does not mutate the base task", () => {
    mergeProposalEdit(base, { goal: "edited", depends: ["x"] });
    expect(base.goal).toBe("proposed goal");
    expect(base.depends).toEqual(["upstream"]);
  });
});
