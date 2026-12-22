// The Hero document model and its pure helpers, split out of HeroesSettings so
// the component stays within its file-size budget and the derivation rules
// (handle slug, default mode, save gate, skill merge) are unit-testable in
// isolation. HeroesSettings re-exports the public surface these tests import.

export type ThinkingEffort = "default" | "low" | "medium" | "high";

// The frozen HeroContextPolicy vocabulary. task_only is required for a Hero to
// run as a delegated child; reply enables reply_to addressing.
export const HERO_CONTEXT_MODES = ["room", "reply", "fresh", "task_only"] as const;
export type HeroContextMode = (typeof HERO_CONTEXT_MODES)[number];
// The display labels live in the locales (settings.heroes.mode.*): they are
// reader-facing copy, and this module is scanned by the hardcoded-copy guard.

// A Hero's permission ceiling is the same three modes a Run runs under, ordered
// by strictness so the tightest option is the first one read.
export const PERMISSION_CEILINGS = ["discuss", "ask", "auto"] as const;

export type SkillBinding = { id: string; mode: "preload" | "available" };

export interface HeroDocument {
  schemaVersion: number;
  handle: string;
  name: string;
  description: string;
  positioning: string;
  icon: string;
  color: string;
  model: { ref: string; thinkingEffort: ThinkingEffort; fallbacks: string[] };
  skills: SkillBinding[];
  authority: "read_only" | "write_workspace";
  permissionCeiling: "discuss" | "auto" | "ask";
  allowedTools: string[];
  context: { defaultMode: HeroContextMode; allowedModes: HeroContextMode[] };
  delegation: {
    admission: "auto_within_budget" | "approval_required" | "deny";
    allowedCallerKinds: string[];
    allowedStrategies: string[];
    maxInvocationsPerParentRun: number;
    maxConcurrentInstances: number;
    budgetCeiling: { maxModelCalls: number; maxToolCalls: number; maxTotalTokens: number; maxOutputTokens: number; maxCostUsdMicros: number; maxWallTimeMs: number };
  };
  outputContract: string;
  maxLoopIterations: number;
  prompt: string;
}

export interface HeroSummary { id: string; name: string; path: string; digest?: string; error?: string }
export interface HeroDetail { id: string; name: string; path: string; digest: string; document: HeroDocument }
export interface CatalogSkill { skillId: string; name: string; description: string }

// The Worker's handle rule (heroesource/parse.go): a lowercase letter followed
// by 1–31 lowercase letters, digits, hyphens or underscores. The UI mirrors it
// so a draft can be gated before the POST that would otherwise be refused.
const HANDLE_PATTERN = /^[a-z][a-z0-9_-]{1,31}$/;
export function isValidHandle(handle: string): boolean {
  return HANDLE_PATTERN.test(handle);
}

// Derive a handle from a display name: lowercase, non-alphanumerics collapsed
// to hyphens, trimmed, capped at 32. A handle must start with a letter, so a
// leading digit is prefixed; a name with no ascii letters (e.g. Chinese) yields
// "" and the author types a handle instead. Pure and unit-tested.
export function slugifyHandle(name: string): string {
  let slug = name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "");
  if (!slug) return "";
  if (!/^[a-z]/.test(slug)) slug = `hero-${slug}`;
  slug = slug.slice(0, 32).replace(/-+$/, "");
  return slug.length >= 2 && /^[a-z]/.test(slug) ? slug : "";
}

// With the default-mode select removed, the default is the first allowed mode in
// canonical order. The document still carries a valid defaultMode (the Worker
// requires it to be present and inside allowedModes); the UI just derives it.
export function nextDefaultMode(allowed: HeroContextMode[]): HeroContextMode {
  // For any non-empty list the find() always succeeds (allowed only holds
  // HeroContextMode values). The ?? chain keeps the function total for the type
  // checker; callers guard empty lists, so the "room" fallback is never written
  // from an empty selection (the Worker would reject it).
  return HERO_CONTEXT_MODES.find((mode) => allowed.includes(mode)) ?? allowed[0] ?? "room";
}

export type HeroBudgetCeiling = HeroDocument["delegation"]["budgetCeiling"];

/**
 * UI convenience presets for the six delegation budget numbers. The preset
 * name is NEVER persisted: the Worker only knows the numbers, and the active
 * preset is derived from them (budgetPresetOf). "standard" equals defaultHero,
 * so a new Hero behaves exactly as before. These are authoring conveniences,
 * not policy ceilings — the Worker enforces the numbers, not the label.
 */
export const HERO_BUDGET_PRESETS = {
  small: { maxModelCalls: 2, maxToolCalls: 4, maxTotalTokens: 8000, maxOutputTokens: 2000, maxCostUsdMicros: 50000, maxWallTimeMs: 60000 },
  standard: { maxModelCalls: 4, maxToolCalls: 8, maxTotalTokens: 20000, maxOutputTokens: 4000, maxCostUsdMicros: 100000, maxWallTimeMs: 120000 },
  large: { maxModelCalls: 12, maxToolCalls: 24, maxTotalTokens: 80000, maxOutputTokens: 16000, maxCostUsdMicros: 400000, maxWallTimeMs: 600000 },
} as const satisfies Record<string, HeroBudgetCeiling>;

export type HeroBudgetPreset = keyof typeof HERO_BUDGET_PRESETS | "custom";

export function budgetPresetOf(budget: HeroBudgetCeiling): HeroBudgetPreset {
  for (const name of Object.keys(HERO_BUDGET_PRESETS) as (keyof typeof HERO_BUDGET_PRESETS)[]) {
    const preset = HERO_BUDGET_PRESETS[name];
    if ((Object.keys(preset) as (keyof HeroBudgetCeiling)[]).every((field) => budget[field] === preset[field])) {
      return name;
    }
  }
  return "custom";
}

export function defaultHero(handle: string, name: string, model: string): HeroDocument {
  return {
    schemaVersion: 1, handle, name, description: "", positioning: "", icon: "bot", color: "neutral",
    model: { ref: model, thinkingEffort: "default", fallbacks: [] }, skills: [],
    authority: "read_only", permissionCeiling: "discuss", allowedTools: ["read", "ls", "grep", "find"],
    context: { defaultMode: "room", allowedModes: ["room", "fresh", "task_only"] },
    delegation: {
      admission: "auto_within_budget", allowedCallerKinds: ["host"], allowedStrategies: ["single", "parallel"],
      maxInvocationsPerParentRun: 16, maxConcurrentInstances: 16,
      budgetCeiling: { ...HERO_BUDGET_PRESETS.standard },
    },
    outputContract: "text-v1", maxLoopIterations: 8,
    prompt: "Perform the requested work independently. Distinguish evidence from assumptions and report a concise result.",
  };
}

// The Worker's default tool registry, minus ask_user: it is a read-only platform
// tool that stays available regardless of the list (agent.allowsToolName), so a
// checkbox for it would promise a switch that does nothing. The purpose text
// lives in the locales (settings.heroes.tool.*) — this module is scanned by the
// hardcoded-copy guard.
export const HERO_TOOL_REFERENCE = [
  "read", "ls", "grep", "find", "write", "edit", "exec", "bash",
  "web_fetch", "git_readonly", "publish_artifact", "todo", "create_skill",
  "search_compacted_history", "submit_result",
] as const;

// An empty allowedTools list means every tool is allowed (see
// agent.allowsToolName: `len(config.AllowedTools) == 0` → allow), so the editor
// has to say so instead of showing "no tools" as the safe default.
export function allowsEveryTool(allowedTools: string[]): boolean {
  return allowedTools.length === 0;
}

// Adds a name to the allowlist the way the Worker normalises it: trimmed,
// deduplicated, case preserved. An empty or already-present name is a no-op.
export function addAllowedTool(allowedTools: string[], name: string): string[] {
  const trimmed = name.trim();
  if (!trimmed || allowedTools.includes(trimmed)) return allowedTools;
  return [...allowedTools, trimmed];
}

export interface HeroFieldDiff { field: string; mine: string; disk: string }

// The conflict dialog used to print two raw JSON blobs and leave the reader to
// spot the difference. Comparing field by field is what the reader is trying to
// do by hand: strings compare as strings so a one-word prompt edit stays
// readable, everything else compares as compact JSON. Field names stay the
// protocol's own (`allowedTools`, `permissionCeiling`) — they are what the file
// on disk says, so renaming them would break the correspondence.
const TEXT_HERO_FIELDS = [
  "handle", "name", "description", "positioning", "icon", "color",
  "authority", "permissionCeiling", "outputContract", "prompt",
] as const;
const STRUCTURED_HERO_FIELDS = ["model", "skills", "allowedTools", "context", "delegation"] as const;

export function diffHeroDocuments(mine: HeroDocument, disk: HeroDocument): HeroFieldDiff[] {
  const rows: HeroFieldDiff[] = [];
  for (const field of TEXT_HERO_FIELDS) {
    if (mine[field] === disk[field]) continue;
    rows.push({ field, mine: mine[field], disk: disk[field] });
  }
  for (const field of STRUCTURED_HERO_FIELDS) {
    const mineText = JSON.stringify(mine[field]);
    const diskText = JSON.stringify(disk[field]);
    if (mineText === diskText) continue;
    rows.push({ field, mine: mineText, disk: diskText });
  }
  if (mine.maxLoopIterations !== disk.maxLoopIterations) {
    rows.push({ field: "maxLoopIterations", mine: String(mine.maxLoopIterations), disk: String(disk.maxLoopIterations) });
  }
  if (mine.schemaVersion !== disk.schemaVersion) {
    rows.push({ field: "schemaVersion", mine: String(mine.schemaVersion), disk: String(disk.schemaVersion) });
  }
  return rows;
}

// A saved model ref can leave the active catalog (provider removed, model
// deactivated). The select must show that ref as unavailable instead of
// falling back to the first option, and a save must not proceed until the
// author picks a model that exists — otherwise the displayed value and the
// stored value silently diverge.
export function isModelRefAvailable(options: { ref: string }[], ref: string): boolean {
  return options.some((option) => option.ref === ref);
}

// Merges a re-typed skill list back onto the existing bindings so that editing
// the Skills field keeps each skill's mode. Ids the user kept take their previous
// mode; ids that are genuinely new default to "available"; removed ids disappear.
export function mergeSkillBindings(next: string[], previous: SkillBinding[]): SkillBinding[] {
  const previousById = new Map(previous.map((binding) => [binding.id, binding]));
  return next.map((id) => previousById.get(id) ?? { id, mode: "available" as const });
}

// One save at a time, plus a "the user edited again while it was in flight"
// flag. The previous code returned early when a save was running, which threw
// the edit away while the header still said Saved.
export function createSaveGate() {
  let running = false;
  let editedWhileSaving = false;
  return {
    /** false means a save is already in flight; the caller should just mark dirty. */
    enter(): boolean {
      if (running) return false;
      running = true;
      editedWhileSaving = false;
      return true;
    },
    markEdited(): void {
      if (running) editedWhileSaving = true;
    },
    /** Consumes the flag: true means another round is needed. */
    takeEdited(): boolean {
      const result = editedWhileSaving;
      editedWhileSaving = false;
      return result;
    },
    leave(): void {
      running = false;
      editedWhileSaving = false;
    },
    get running(): boolean {
      return running;
    },
  };
}

// A save answers with the document the Worker normalised. When the user typed
// during that round trip their text wins and only the new digest is adopted, so
// the next round submits what they actually see.
export function mergeSavedDetail(updated: HeroDetail, editedWhileSaving: HeroDocument | null): HeroDetail {
  return editedWhileSaving ? { ...updated, document: editedWhileSaving } : updated;
}

// Text fields update locally and only save on blur. Between those two events the
// file on disk is older than the screen, and the header must say so instead of
// showing the same green "Saved" as a settled document. A counter of local edits
// (reset when a save lands) is enough: no per-keystroke document comparison.
export type HeroSaveState = "saving" | "unsaved" | "saved";

export function heroSaveState(saving: boolean, dirtyTick: number): HeroSaveState {
  if (saving) return "saving";
  return dirtyTick > 0 ? "unsaved" : "saved";
}

// A refused save leaves the screen showing a value the Worker does not hold. The
// select and checkbox controls save without touching the edit counter, so the
// failure itself has to raise it — otherwise the header falls back to the green
// "Saved" the next render while the form still shows the rejected value.
export function dirtyAfterRefusal(dirtyTick: number): number {
  return Math.max(dirtyTick, 1);
}
