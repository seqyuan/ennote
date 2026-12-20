import { describe, expect, it } from "vitest";
import type { components } from "@/lib/worker-api.gen";
import { canContinue, mergeCardEdits, seedDraftFromProposal } from "@/components/settings/hero-builder-model";

type PortableHeroDocument = components["schemas"]["PortableHeroDocument"];

function proposalDocument(): PortableHeroDocument {
  return {
    schemaVersion: 1, handle: "reviewer", name: "Reviewer", description: "Reviews a change",
    positioning: "", icon: "bot", color: "neutral",
    model: { ref: "provider/model", thinkingEffort: "default", fallbacks: [] },
    skills: [{ id: "global/web-search", mode: "available" }],
    authority: "read_only", permissionCeiling: "discuss", allowedTools: ["read", "grep"],
    context: { defaultMode: "room", allowedModes: ["room", "task_only"], ownExecutionContinuity: "none" },
    delegation: {
      admission: "auto_within_budget", allowedCallerKinds: ["host"], allowedStrategies: ["single"],
      maxInvocationsPerParentRun: 4, maxConcurrentInstances: 2,
      budgetCeiling: { maxModelCalls: 4, maxToolCalls: 8, maxTotalTokens: 20000, maxOutputTokens: 4000, maxCostUsdMicros: 100000, maxWallTimeMs: 120000 },
    },
    outputContract: "text-v1", maxLoopIterations: 8, prompt: "Review evidence independently.",
  };
}

// Continue seeds the editor's unsaved draft. The seed must be a copy: a later
// edit in the form can never mutate the proposal the conversation still shows.
describe("seedDraftFromProposal", () => {
  it("maps the document into the form's HeroDocument shape", () => {
    const seed = seedDraftFromProposal(proposalDocument());
    expect(seed.handle).toBe("reviewer");
    expect(seed.allowedTools).toEqual(["read", "grep"]);
    expect(seed.context.allowedModes).toEqual(["room", "task_only"]);
    expect(seed.prompt).toBe("Review evidence independently.");
  });

  it("copies arrays so editing the seed cannot mutate the proposal", () => {
    const document = proposalDocument();
    const seed = seedDraftFromProposal(document);
    seed.allowedTools.push("bash");
    seed.context.allowedModes.push("fresh");
    seed.skills.push({ id: "another", mode: "preload" });
    expect(document.allowedTools).toEqual(["read", "grep"]);
    expect(document.context.allowedModes).toEqual(["room", "task_only"]);
    expect(document.skills).toHaveLength(1);
  });
});

describe("mergeCardEdits", () => {
  it("overrides only the edited fields", () => {
    const seed = seedDraftFromProposal(proposalDocument());
    const merged = mergeCardEdits(seed, { name: "New name", prompt: "New prompt" });
    expect(merged.name).toBe("New name");
    expect(merged.prompt).toBe("New prompt");
    expect(merged.handle).toBe("reviewer");
    expect(merged.description).toBe("Reviews a change");
  });

  it("leaves the document untouched when nothing is edited", () => {
    const seed = seedDraftFromProposal(proposalDocument());
    expect(mergeCardEdits(seed, {})).toEqual(seed);
  });
});

// Continue is gated on the server's blockers plus the fields the form needs to
// create; reported/publish findings never gate (they are not passed here).
describe("canContinue", () => {
  const seed = seedDraftFromProposal(proposalDocument());

  it("allows a clean draft with name, prompt, and a valid handle", () => {
    expect(canContinue(seed, [], false)).toBe(true);
  });

  it("blocks while a send is in flight", () => {
    expect(canContinue(seed, [], true)).toBe(false);
  });

  it("blocks on any server blocker", () => {
    expect(canContinue(seed, [{ code: "document_invalid", message: "prompt must not be empty" }], false)).toBe(false);
  });

  it("blocks an empty name or prompt", () => {
    expect(canContinue({ ...seed, name: "  " }, [], false)).toBe(false);
    expect(canContinue({ ...seed, prompt: "" }, [], false)).toBe(false);
  });

  it("blocks an invalid handle", () => {
    expect(canContinue({ ...seed, handle: "Bad Handle" }, [], false)).toBe(false);
  });
});
