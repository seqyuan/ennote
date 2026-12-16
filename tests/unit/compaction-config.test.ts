import { describe, expect, it } from "vitest";

import {
  COMPACTION_MODES, buildCompactionConfig, cleanModelOverrides, defaultCompactionForm,
  visibleCompactionGroups, type CompactionFormState,
} from "@/lib/compaction-config";

// Applicability was read from the Worker runtime (internal/compaction/service.go
// Prepare/RecoverOverflow, run.go, store/compactions.go AutoAllowed): the
// auto-trigger, breaker/cooldown and overflow-recovery knobs only gate
// manual_and_auto; tail/summary budgets and per-model overrides apply to any
// compaction. These tests pin that disclosure map and the submit payload.
describe("mode-driven disclosure", () => {
  it("offers exactly the Worker's three modes", () => {
    expect([...COMPACTION_MODES]).toEqual(["disabled", "manual_only", "manual_and_auto"]);
  });

  it("disabled shows no field groups", () => {
    expect(visibleCompactionGroups("disabled")).toEqual({
      trigger: false, tail: false, summary: false, recovery: false, overrides: false,
    });
  });

  it("manual_only shows the budgets that manual compaction uses, not the auto knobs", () => {
    expect(visibleCompactionGroups("manual_only")).toEqual({
      trigger: false, tail: true, summary: true, recovery: false, overrides: true,
    });
  });

  it("manual_and_auto shows every group", () => {
    expect(visibleCompactionGroups("manual_and_auto")).toEqual({
      trigger: true, tail: true, summary: true, recovery: true, overrides: true,
    });
  });
});

describe("default form", () => {
  it("matches the values the previous all-fields form pre-filled", () => {
    const form = defaultCompactionForm();
    expect(form).toMatchObject({
      mode: "manual_only", triggerRatio: "0.75", keepRecentTurns: "2", tailTokenRatio: "0.2",
      tailMinTokens: "8000", tailMaxTokens: "32000", summaryInputRatio: "0.7", summaryMaxOutputTokens: "4096",
      failureCooldownSeconds: "600", ineffectiveReclaimRatio: "0.1", ineffectiveLimit: "3",
      allowHistoryLookup: true, allowOverflowRecovery: true, includeReasoning: false,
    });
  });

  it("returns a fresh object so an edit cannot mutate the shared default", () => {
    const form = defaultCompactionForm();
    form.triggerRatio = "0.5";
    expect(defaultCompactionForm().triggerRatio).toBe("0.75");
  });
});

describe("submit payload", () => {
  it("is byte-equivalent to the previous all-fields submit at defaults", () => {
    expect(buildCompactionConfig(defaultCompactionForm(), [])).toEqual({
      mode: "manual_only",
      triggerRatio: 0.75, keepRecentTurns: 2, tailTokenRatio: 0.2, tailMinTokens: 8000, tailMaxTokens: 32000,
      summaryInputRatio: 0.7, compactionModelProfileId: null, summaryMaxOutputTokens: 4096,
      includeReasoning: false, allowHistoryLookup: true,
      allowOverflowRecovery: false, maxOverflowRecoveries: 0,
      ineffectiveReclaimRatio: 0.1, ineffectiveLimit: 3, failureCooldownSeconds: 600,
      promptVersion: "v1",
    });
  });

  it("enables overflow recovery only under manual_and_auto", () => {
    const auto: CompactionFormState = { ...defaultCompactionForm(), mode: "manual_and_auto" };
    expect(buildCompactionConfig(auto, [])).toMatchObject({ allowOverflowRecovery: true, maxOverflowRecoveries: 1 });
    const off: CompactionFormState = { ...auto, allowOverflowRecovery: false };
    expect(buildCompactionConfig(off, [])).toMatchObject({ allowOverflowRecovery: false, maxOverflowRecoveries: 0 });
    // manual_only keeps the previous behavior: checked box or not, recovery is off.
    expect(buildCompactionConfig(defaultCompactionForm(), [])).toMatchObject({ allowOverflowRecovery: false, maxOverflowRecoveries: 0 });
  });

  it("keeps hidden fields' values in the payload (no silent divergence)", () => {
    const form: CompactionFormState = { ...defaultCompactionForm(), mode: "manual_only", triggerRatio: "0.6", failureCooldownSeconds: "120" };
    expect(buildCompactionConfig(form, [])).toMatchObject({ triggerRatio: 0.6, failureCooldownSeconds: 120 });
  });

  it("maps an empty summary model to null and a chosen one to its id", () => {
    expect(buildCompactionConfig(defaultCompactionForm(), []).compactionModelProfileId).toBeNull();
    const form = { ...defaultCompactionForm(), compactionModelProfileId: "model-1" };
    expect(buildCompactionConfig(form, []).compactionModelProfileId).toBe("model-1");
  });

  it("omits modelPolicies when no row has a model, and keeps only set fields", () => {
    expect(buildCompactionConfig(defaultCompactionForm(), [{ modelProfileId: "" }])).not.toHaveProperty("modelPolicies");
    const payload = buildCompactionConfig(defaultCompactionForm(), [
      { modelProfileId: "", triggerRatio: 0.5 },
      { modelProfileId: "model-1", tailMaxTokens: 16000 },
    ]);
    expect(payload.modelPolicies).toEqual([{ modelProfileId: "model-1", tailMaxTokens: 16000 }]);
  });
});

describe("cleanModelOverrides", () => {
  it("drops unselected rows and undefined fields", () => {
    expect(cleanModelOverrides([
      { modelProfileId: "" },
      { modelProfileId: "m", triggerRatio: undefined, summaryMaxOutputTokens: 2048 },
    ])).toEqual([{ modelProfileId: "m", summaryMaxOutputTokens: 2048 }]);
  });
});