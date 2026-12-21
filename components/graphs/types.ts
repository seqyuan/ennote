import type { components } from "@/lib/worker-api.gen";
import type { ModelProfile } from "@/components/settings/types";

// The Graph surface reads the contract's own types. It used to restate them, and
// the copies had already drifted: `GraphSummary.latestVersion` was optional here
// while the Worker always answers it, so `tsc` could not flag a reader that
// assumed the field might be missing.
export type ThinkingEffort = components["schemas"]["ThinkingEffort"];
export type GraphSummary = components["schemas"]["GraphSummary"];
export type ImmutableFileRevision = components["schemas"]["ImmutableFileRevision"];
export type FlowAcceptanceDecl = components["schemas"]["FlowAcceptanceDecl"];

// The unified Graph authoring document is the Agent Flow FlowDefinition. The
// contract declares `definition` loosely (additionalProperties: true), so the
// editor restates the fields it reads and writes.
export interface FlowPort {
  type: string;
  required?: boolean;
  // Element type of a `list` port; meaningless for every other type. The task
  // form does not edit it, but a PATCH must not drop it on the way through.
  items?: string;
  // The task whose output fills this flow output port. Without it the port binds
  // to the task named after it; publish rejects a port with neither.
  from?: string;
}

export interface FlowTaskBudget {
  tokens?: number;
}

export interface FlowFanOut {
  min: number;
  max: number;
  // A declared `list` input frozen at Run start; min/max bound the element
  // count instead of supplying it. The form does not edit it yet; a PATCH must
  // round-trip it.
  over?: string;
}

export interface FlowTerminal {
  status: string;
  output?: string;
  // The task whose output fills `output` on this exit. A branch flow needs it:
  // each branch produces the same port from a different task. The form does not
  // edit it, but a PATCH must round-trip it.
  from?: string;
}

export interface FlowRouteWhen {
  task: string;
  field: string;
  op: string;
  value?: unknown;
}

export interface FlowRouteEntry {
  // An entry with no `when` is the fallback; a route declares exactly one.
  when?: FlowRouteWhen;
  to: string;
}

export interface FlowTask {
  hero?: string;
  skills?: string[];
  goal?: string;
  depends?: string[];
  type?: string;
  command?: string;
  fanOut?: FlowFanOut;
  budget?: FlowTaskBudget;
  terminal?: FlowTerminal;
  // The task's result contract: field name -> typed port. The task form does not
  // edit it yet, but a PATCH must round-trip it: saving a goal would otherwise
  // delete the outputs contract the Graph declared.
  outputs?: Record<string, FlowPort>;
  next?: Record<string, string>;
  // Declarative predicate branches on structured upstream output. The task form
  // does not edit it yet, but a PATCH must round-trip it: saving a goal would
  // otherwise delete the conditional edges the Graph declared.
  route?: FlowRouteEntry[];
  writes?: string[];
  // The clause the Worker freezes at Run start and verifies against the
  // workspace afterwards. The task form does not edit it yet, but a Task that
  // the editor PATCHes must not drop it on the way through: saving a goal would
  // otherwise delete the acceptance clause the Graph declared.
  acceptance?: FlowAcceptanceDecl[];
}

export interface FlowConvergenceRule {
  from: string;
  to: string;
  maxRounds: number;
}

export interface FlowParallelism {
  max?: number;
  allowDisjointWriters?: boolean;
  isolation?: "" | "worktree";
}

// How long a flow tolerates a delayable provider failure (rate limit, credential)
// before failing the task. Zero keeps the default for that bound. The form does not
// edit it, but a PATCH must round-trip it.
export interface FlowInfraHold {
  maxCount?: number;
  maxWallClockMinutes?: number;
}

export interface FlowDefinition {
  schemaVersion: number;
  id: string;
  name?: string;
  version?: number;
  description?: string;
  inputs?: Record<string, FlowPort>;
  outputs?: Record<string, FlowPort>;
  budget: { maxTotalTokens: number };
  tasks: Record<string, FlowTask>;
  convergence?: FlowConvergenceRule[];
  parallelism?: FlowParallelism;
  infraHold?: FlowInfraHold;
}

// GraphDetail carries the unified Graph definition.
export type GraphDetail = Omit<components["schemas"]["GraphDetail"], "definition"> & {
  definition?: FlowDefinition;
};

export interface ModelOption {
  ref: string;
  label: string;
  model: ModelProfile;
}

export function modelOptions(models: ModelProfile[]): ModelOption[] {
  return models
    .filter((model) => model.status === "active")
    .map((model) => ({
      ref: `${model.providerId}/${model.modelName}`,
      label: model.displayName || model.modelName,
      model,
    }));
}
