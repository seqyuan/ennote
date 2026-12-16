/**
 * Mode-aware editing of the Worker's compaction policy config.
 *
 * The schema and its validation are owned by the Worker
 * (internal/store/policies.go + internal/domain/compaction.go). This module
 * only decides which fields the editor *shows* for a mode and how the form
 * state maps back to the same config object the create endpoint already
 * accepts — it never reshapes the contract.
 *
 * Applicability was read from the runtime, not assumed:
 *  - auto-trigger (triggerRatio), the failure cooldown / ineffective breaker
 *    (failureCooldownSeconds, ineffectiveReclaimRatio, ineffectiveLimit) and
 *    overflow recovery (allowOverflowRecovery) only gate `manual_and_auto`
 *    (internal/compaction/service.go Prepare/RecoverOverflow, run.go).
 *  - tail budget, summary budget, includeReasoning and per-model overrides
 *    apply to any compaction, so they show for `manual_only` too.
 *  - `disabled` runs no compaction at all (manual is refused), so only the
 *    mode/name remain.
 * Hidden fields keep their values; the submitted payload is unchanged from the
 * previous all-fields form, so a version created here is byte-equivalent.
 */

export type CompactionMode = "disabled" | "manual_only" | "manual_and_auto";

export const COMPACTION_MODES: readonly CompactionMode[] = ["disabled", "manual_only", "manual_and_auto"];

/** Labeled field groups the editor can disclose per mode. */
export type CompactionGroup = "trigger" | "tail" | "summary" | "recovery" | "overrides";

export function visibleCompactionGroups(mode: CompactionMode): Record<CompactionGroup, boolean> {
  if (mode === "disabled") {
    return { trigger: false, tail: false, summary: false, recovery: false, overrides: false };
  }
  const auto = mode === "manual_and_auto";
  return { trigger: auto, tail: true, summary: true, recovery: auto, overrides: true };
}

/** Per-model budget override row (only non-empty fields override the default). */
export interface CompactionModelOverride {
  modelProfileId: string;
  triggerRatio?: number;
  tailMaxTokens?: number;
  summaryMaxOutputTokens?: number;
}

/** Form state. Numeric fields are kept as the input strings so typing behaves
 *  like the native inputs; they are converted once, at submit. */
export interface CompactionFormState {
  mode: CompactionMode;
  triggerRatio: string;
  keepRecentTurns: string;
  tailTokenRatio: string;
  tailMinTokens: string;
  tailMaxTokens: string;
  summaryInputRatio: string;
  summaryMaxOutputTokens: string;
  compactionModelProfileId: string;
  failureCooldownSeconds: string;
  ineffectiveReclaimRatio: string;
  ineffectiveLimit: string;
  allowHistoryLookup: boolean;
  allowOverflowRecovery: boolean;
  includeReasoning: boolean;
}

/** The same starting values the previous all-fields form pre-filled. */
export const DEFAULT_COMPACTION_FORM: CompactionFormState = {
  mode: "manual_only",
  triggerRatio: "0.75",
  keepRecentTurns: "2",
  tailTokenRatio: "0.2",
  tailMinTokens: "8000",
  tailMaxTokens: "32000",
  summaryInputRatio: "0.7",
  summaryMaxOutputTokens: "4096",
  compactionModelProfileId: "",
  failureCooldownSeconds: "600",
  ineffectiveReclaimRatio: "0.1",
  ineffectiveLimit: "3",
  allowHistoryLookup: true,
  allowOverflowRecovery: true,
  includeReasoning: false,
};

export function defaultCompactionForm(): CompactionFormState {
  return { ...DEFAULT_COMPACTION_FORM };
}

/** Drop rows with no model selected and keep only the fields that were set. */
export function cleanModelOverrides(rows: CompactionModelOverride[]): CompactionModelOverride[] {
  return rows
    .filter((row) => row.modelProfileId)
    .map((row) => ({
      modelProfileId: row.modelProfileId,
      ...(row.triggerRatio !== undefined ? { triggerRatio: row.triggerRatio } : {}),
      ...(row.tailMaxTokens !== undefined ? { tailMaxTokens: row.tailMaxTokens } : {}),
      ...(row.summaryMaxOutputTokens !== undefined ? { summaryMaxOutputTokens: row.summaryMaxOutputTokens } : {}),
    }));
}

/**
 * Build the exact config the create endpoint accepts. This mirrors the previous
 * submit byte-for-byte: every numeric field is sent (hidden ones keep their
 * values), overflow recovery is only enabled under `manual_and_auto`, and
 * `maxOverflowRecoveries` tracks it. promptVersion stays "v1".
 */
export function buildCompactionConfig(
  form: CompactionFormState,
  overrides: CompactionModelOverride[],
): Record<string, unknown> {
  const overflow = form.mode === "manual_and_auto" && form.allowOverflowRecovery;
  const modelPolicies = cleanModelOverrides(overrides);
  return {
    mode: form.mode,
    triggerRatio: Number(form.triggerRatio),
    keepRecentTurns: Number(form.keepRecentTurns),
    tailTokenRatio: Number(form.tailTokenRatio),
    tailMinTokens: Number(form.tailMinTokens),
    tailMaxTokens: Number(form.tailMaxTokens),
    summaryInputRatio: Number(form.summaryInputRatio),
    compactionModelProfileId: form.compactionModelProfileId || null,
    summaryMaxOutputTokens: Number(form.summaryMaxOutputTokens),
    ...(modelPolicies.length > 0 ? { modelPolicies } : {}),
    includeReasoning: form.includeReasoning,
    allowHistoryLookup: form.allowHistoryLookup,
    allowOverflowRecovery: overflow,
    maxOverflowRecoveries: overflow ? 1 : 0,
    ineffectiveReclaimRatio: Number(form.ineffectiveReclaimRatio),
    ineffectiveLimit: Number(form.ineffectiveLimit),
    failureCooldownSeconds: Number(form.failureCooldownSeconds),
    promptVersion: "v1",
  };
}