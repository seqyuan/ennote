// Preset Graph shapes offered when creating one. A template is a starting point:
// it seeds a Task DAG (and a Graph-local Hero per Task) the author still adjusts
// before publishing. The created Graph keeps the Worker's default budget.
//
// Only identifiers live here — the template id, the suggested Graph id, the Task
// ids and their depends. Name, description and each Task goal are reader-facing
// copy and come from the locales under settings.graph.template.<id>.*, so this
// module stays clean for the hardcoded-copy guard.

import { defaultLocalHero, localHeroHandleFor, type PortableHeroDocument } from "@/lib/local-hero";
import type { FlowTask } from "./types";

export interface GraphTemplate {
  /** Also the locale key segment: settings.graph.template.<id>.* */
  id: string;
  /** A valid ASCII Graph id suggested in the create form. */
  graphId: string;
  /** Task id -> its depends, in topological order. Every Task gets a local Hero. */
  tasks: Record<string, string[]>;
}

export const GRAPH_TEMPLATES: GraphTemplate[] = [
  {
    id: "qc-review",
    graphId: "qc-review",
    // A diamond: stats and audit both read inspect and run in parallel; report
    // joins them. It shows what a Graph adds over a single chat — fan-out and join.
    tasks: {
      inspect: [],
      stats: ["inspect"],
      audit: ["inspect"],
      report: ["stats", "audit"],
    },
  },
  {
    id: "research-brief",
    graphId: "research-brief",
    tasks: {
      gather: [],
      synthesize: ["gather"],
      report: ["synthesize"],
    },
  },
];

/** One PATCH body the create flow sends to seed a template Task. */
export interface TemplateSeedOp {
  id: string;
  value: FlowTask;
  localHero?: PortableHeroDocument;
}

/**
 * The seed ops a template produces, in Task order. Each Task references a
 * Graph-local Hero created in the same PATCH, so a seeded Task never points at a
 * hero.md nobody wrote. goalFor resolves each Task's goal from the locales.
 */
export function graphTemplateSeedOps(
  template: GraphTemplate, modelRef: string, goalFor: (taskId: string) => string,
): TemplateSeedOp[] {
  return Object.entries(template.tasks).map(([taskId, depends]) => {
    const handle = localHeroHandleFor(taskId);
    const value: FlowTask = { goal: goalFor(taskId), depends: [...depends] };
    if (!handle) return { id: taskId, value };
    value.hero = `local/${handle}`;
    return { id: taskId, value, localHero: defaultLocalHero(handle, taskId, modelRef) };
  });
}