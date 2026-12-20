import { describe, expect, it } from "vitest";

import { GRAPH_TEMPLATES, graphTemplateSeedOps } from "@/components/graphs/graph-templates";

const goalFor = (taskId: string) => `goal:${taskId}`;

describe("graph templates", () => {
  it("seeds every Task with a Graph-local Hero created in the same op", () => {
    const template = GRAPH_TEMPLATES.find((item) => item.id === "qc-review")!;
    const ops = graphTemplateSeedOps(template, "provider/model", goalFor);
    expect(ops.map((op) => op.id)).toEqual(["inspect", "stats", "audit", "report"]);
    for (const op of ops) {
      expect(op.value.hero).toBe(`local/${op.id}`);
      expect(op.value.goal).toBe(`goal:${op.id}`);
      expect(op.localHero?.handle).toBe(op.id);
      expect(op.localHero?.model.ref).toBe("provider/model");
    }
  });

  it("preserves the declared depends without sharing the template's array", () => {
    const template = GRAPH_TEMPLATES.find((item) => item.id === "qc-review")!;
    const ops = graphTemplateSeedOps(template, "provider/model", goalFor);
    const report = ops.find((op) => op.id === "report")!;
    expect(report.value.depends).toEqual(["stats", "audit"]);
    report.value.depends!.push("intruder");
    expect(template.tasks.report).toEqual(["stats", "audit"]);
  });

  it("seeds dependencies before their dependents (topological order)", () => {
    for (const template of GRAPH_TEMPLATES) {
      const ops = graphTemplateSeedOps(template, "provider/model", goalFor);
      const seen = new Set<string>();
      for (const op of ops) {
        for (const dependency of op.value.depends ?? []) expect(seen.has(dependency)).toBe(true);
        seen.add(op.id);
      }
    }
  });
});