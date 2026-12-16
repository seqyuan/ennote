import { describe, expect, it } from "vitest";

import { planModelSync, type BeforeModel } from "../../lib/model-sync";

const before: BeforeModel[] = [
  { id: "p/a", modelName: "a", displayName: "A", contextWindow: 1000, maxOutputTokens: 500, supportsVision: false, supportsToolUse: true, supportsThinking: false, thinkingDialect: "none", supportedThinkingEfforts: ["default"] },
  { id: "p/b", modelName: "b", displayName: "b", contextWindow: 2000, maxOutputTokens: 1000, supportsVision: true, supportsToolUse: false, supportsThinking: true, thinkingDialect: "openai_reasoning_effort", supportedThinkingEfforts: ["default", "low", "medium", "high"] },
];

describe("planModelSync", () => {
  it("creates drafted models that do not exist and deletes dropped ones", () => {
    const plan = planModelSync("p", before, [
      { id: "a", name: "A", contextWindow: 1000, maxTokens: 500 },
      { id: "c", name: "C", contextWindow: 3000 },
    ]);
    expect(plan.toCreate).toEqual([
      { providerId: "p", modelName: "c", displayName: "C", contextWindow: 3000, maxOutputTokens: 16384 },
    ]);
    expect(plan.toDelete).toEqual(["p/b"]);
    expect(plan.toUpdate).toEqual([]);
  });

  it("updates changed existing models in place", () => {
    const plan = planModelSync("p", before, [
      { id: "a", name: "A", contextWindow: 1500, maxTokens: 500 },
      { id: "b", name: "B", contextWindow: 2000, maxTokens: 8000 },
    ]);
    expect(plan.toCreate).toEqual([]);
    expect(plan.toDelete).toEqual([]);
    expect(plan.toUpdate).toEqual([
      { id: "p/a", input: { displayName: "A", contextWindow: 1500, maxOutputTokens: 500 } },
      { id: "p/b", input: { displayName: "B", contextWindow: 2000, maxOutputTokens: 8000 } },
    ]);
  });

  it("clears a custom display name back to the model id", () => {
    // `a` has a custom name "A"; dropping the name clears it to "a".
    const plan = planModelSync("p", before, [
      { id: "a", contextWindow: 1000, maxTokens: 500 },
      { id: "b", contextWindow: 2000, maxTokens: 1000 },
    ]);
    expect(plan.toUpdate).toEqual([
      { id: "p/a", input: { displayName: null, contextWindow: 1000, maxOutputTokens: 500 } },
    ]);
    expect(plan.toDelete).toEqual([]);
    expect(plan.toCreate).toEqual([]);
  });

  it("keeps unchanged models untouched", () => {
    const plan = planModelSync("p", before, [
      { id: "a", name: "A", contextWindow: 1000, maxTokens: 500 },
      { id: "b", contextWindow: 2000, maxTokens: 1000 },
    ]);
    expect(plan).toEqual({ toCreate: [], toDelete: [], toUpdate: [] });
  });

  it("ignores drafts with empty ids", () => {
    const plan = planModelSync("p", [], [{ id: "" }, { id: "  " }]);
    expect(plan.toCreate).toEqual([]);
  });

  it("updates a model when a capability toggle changes", () => {
    const plan = planModelSync("p", before, [
      { id: "a", name: "A", contextWindow: 1000, maxTokens: 500, supportsVision: true, supportsToolUse: true },
      { id: "b", contextWindow: 2000, maxTokens: 1000, supportsVision: true, supportsToolUse: false },
    ]);
    expect(plan.toUpdate).toEqual([
      { id: "p/a", input: { displayName: "A", contextWindow: 1000, maxOutputTokens: 500, supportsVision: true, supportsToolUse: true } },
    ]);
    expect(plan.toCreate).toEqual([]);
    expect(plan.toDelete).toEqual([]);
  });

  it("leaves a model untouched when its capabilities are unchanged", () => {
    const plan = planModelSync("p", before, [
      { id: "a", name: "A", contextWindow: 1000, maxTokens: 500, supportsVision: false, supportsToolUse: true },
      { id: "b", contextWindow: 2000, maxTokens: 1000, supportsVision: true, supportsToolUse: false },
    ]);
    expect(plan).toEqual({ toCreate: [], toDelete: [], toUpdate: [] });
  });

  it("creates a model with explicitly enabled capabilities", () => {
    const plan = planModelSync("p", before, [
      { id: "a", name: "A", contextWindow: 1000, maxTokens: 500, supportsVision: false, supportsToolUse: true },
      { id: "b", contextWindow: 2000, maxTokens: 1000, supportsVision: true, supportsToolUse: false },
      { id: "c", name: "C", contextWindow: 3000, supportsVision: true, supportsToolUse: true },
    ]);
    expect(plan.toCreate).toEqual([
      { providerId: "p", modelName: "c", displayName: "C", contextWindow: 3000, maxOutputTokens: 16384, supportsVision: true, supportsToolUse: true },
    ]);
  });

  it("omits disabled capabilities on create (the create path cannot declare false)", () => {
    const plan = planModelSync("p", [], [
      { id: "x", contextWindow: 4000, maxTokens: 1000, supportsVision: false, supportsToolUse: false },
    ]);
    expect(plan.toCreate).toEqual([
      { providerId: "p", modelName: "x", contextWindow: 4000, maxOutputTokens: 1000 },
    ]);
  });

  it("updates a model when thinking is toggled on, sending the coupled triple", () => {
    const plan = planModelSync("p", before, [
      { id: "a", name: "A", contextWindow: 1000, maxTokens: 500, supportsVision: false, supportsToolUse: true, supportsThinking: true, thinkingDialect: "openai_reasoning_effort", supportedThinkingEfforts: ["default", "low", "medium", "high"] },
      { id: "b", contextWindow: 2000, maxTokens: 1000, supportsVision: true, supportsToolUse: false, supportsThinking: true, thinkingDialect: "openai_reasoning_effort", supportedThinkingEfforts: ["default", "low", "medium", "high"] },
    ]);
    expect(plan.toUpdate).toEqual([
      { id: "p/a", input: { displayName: "A", contextWindow: 1000, maxOutputTokens: 500, supportsVision: false, supportsToolUse: true, supportsThinking: true, thinkingDialect: "openai_reasoning_effort", supportedThinkingEfforts: ["default", "low", "medium", "high"] } },
    ]);
  });

  it("creates a model with thinking enabled and its dialect/efforts", () => {
    const plan = planModelSync("p", [], [
      { id: "r", contextWindow: 8000, maxTokens: 2000, supportsThinking: true, thinkingDialect: "openai_reasoning_effort", supportedThinkingEfforts: ["default", "low", "medium", "high"] },
    ]);
    expect(plan.toCreate).toEqual([
      { providerId: "p", modelName: "r", contextWindow: 8000, maxOutputTokens: 2000, supportsThinking: true, thinkingDialect: "openai_reasoning_effort", supportedThinkingEfforts: ["default", "low", "medium", "high"] },
    ]);
  });
});
