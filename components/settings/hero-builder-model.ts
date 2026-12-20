// Pure helpers for the Hero Builder's draft card and its handoff into the Hero
// editor. Split out so the gating and the copy semantics are unit-testable
// without rendering, the same way hero-model.ts and hero-templates.ts are.

import type { components } from "@/lib/worker-api.gen";
import { isValidHandle, type HeroDocument } from "./hero-model";

type PortableHeroDocument = components["schemas"]["PortableHeroDocument"];
type HeroBuilderDiagnostic = components["schemas"]["HeroBuilderDiagnostic"];

/** The four fields the draft card lets the author edit before continuing. */
export interface HeroCardEdits {
  name?: string;
  description?: string;
  handle?: string;
  prompt?: string;
}

/** Apply the card's local edits onto a proposal document, leaving the rest. */
export function mergeCardEdits(document: HeroDocument, edits: HeroCardEdits): HeroDocument {
  return {
    ...document,
    name: edits.name ?? document.name,
    description: edits.description ?? document.description,
    handle: edits.handle ?? document.handle,
    prompt: edits.prompt ?? document.prompt,
  };
}

/**
 * Continue is enabled only when nothing blocks the draft and the form could
 * actually create it: a name, a prompt, and a valid handle. The blocker list is
 * the server's `diagnostics` (ValidateForWrite / empty tools / invalid handle);
 * reported and publish findings never gate.
 */
export function canContinue(document: HeroDocument, blockers: HeroBuilderDiagnostic[], busy: boolean): boolean {
  return !busy
    && blockers.length === 0
    && document.name.trim() !== ""
    && document.prompt.trim() !== ""
    && isValidHandle(document.handle.trim());
}

/**
 * Seed the editor's unsaved draft from a proposal. The document is copied, not
 * referenced (the same discipline heroFromTemplate follows), so a later edit in
 * the form can never mutate the proposal the conversation still shows. The
 * builder strips acceptanceKinds/reportContract server-side; this constructs
 * exactly the HeroDocument shape the form edits, field by field.
 */
export function seedDraftFromProposal(document: PortableHeroDocument): HeroDocument {
  return {
    schemaVersion: document.schemaVersion,
    handle: document.handle,
    name: document.name,
    description: document.description,
    positioning: document.positioning,
    icon: document.icon,
    color: document.color,
    model: { ref: document.model.ref, thinkingEffort: document.model.thinkingEffort, fallbacks: [...document.model.fallbacks] },
    skills: document.skills.map((binding) => ({ id: binding.id, mode: binding.mode })),
    authority: document.authority,
    permissionCeiling: document.permissionCeiling,
    allowedTools: [...document.allowedTools],
    context: {
      defaultMode: document.context.defaultMode,
      allowedModes: [...document.context.allowedModes],
      ownExecutionContinuity: document.context.ownExecutionContinuity,
    },
    delegation: {
      admission: document.delegation.admission,
      allowedCallerKinds: [...document.delegation.allowedCallerKinds],
      allowedStrategies: [...document.delegation.allowedStrategies],
      maxInvocationsPerParentRun: document.delegation.maxInvocationsPerParentRun,
      maxConcurrentInstances: document.delegation.maxConcurrentInstances,
      budgetCeiling: { ...document.delegation.budgetCeiling },
    },
    outputContract: document.outputContract,
    maxLoopIterations: document.maxLoopIterations,
    prompt: document.prompt,
  };
}
