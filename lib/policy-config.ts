/**
 * Structured editing of the Worker's policy configs (tool / turn / vision).
 *
 * The schema is owned by the Worker: `validatePolicyConfig` in
 * internal/store/policies.go decodes each kind strictly (unknown fields are
 * rejected) and answers with the legal mode values mirrored in POLICY_MODES
 * below. This module only changes how the UI edits the same config object —
 * it never reshapes the contract. Fields a structured control cannot
 * faithfully represent (deniedSubcommands, allowPipes, redactPatterns,
 * promptVersion, …) stay editable through the advanced JSON view, which
 * parses into the same object.
 */

export type StructuredPolicyKind = "tool" | "turn" | "vision";

/** Legal `mode` values per kind, exactly as the Worker validates them. */
export const POLICY_MODES: Record<StructuredPolicyKind, readonly string[]> = {
  tool: ["allow_existing_behavior", "restricted", "discuss", "ask", "auto"],
  turn: ["fixed_model", "context_upgrade"],
  vision: ["reject", "route", "describe"],
};

/** The builtin registry's tool names (internal/tools/defaults.go). An empty
 *  allowlist means every tool is allowed; ask_user is always available. */
export const KNOWN_TOOL_NAMES: readonly string[] = [
  "read", "write", "edit", "ls", "grep", "find",
  "exec", "bash", "web_fetch", "git_readonly", "ask_user", "publish_artifact",
];

/** The same starting configs the raw-JSON editor pre-filled, as objects. */
export const DEFAULT_POLICY_CONFIGS: Record<StructuredPolicyKind, Record<string, unknown>> = {
  tool: { mode: "restricted", allowedTools: ["read", "ls", "grep", "find"], allowedExecutables: ["git", "rg"], maxTimeoutSeconds: 300 },
  turn: { mode: "context_upgrade", threshold: 0.7, candidateModelProfileIds: [] },
  vision: { mode: "reject", maxImageBytes: 10485760, maxPixels: 40000000 },
};

export function defaultPolicyConfig(kind: StructuredPolicyKind): Record<string, unknown> {
  return JSON.parse(JSON.stringify(DEFAULT_POLICY_CONFIGS[kind])) as Record<string, unknown>;
}

export function policyConfigToText(config: Record<string, unknown>): string {
  return JSON.stringify(config, null, 2);
}

/** A config error as a message key rather than a sentence, so the same check
 *  reads in either locale and the unit test asserts the rule, not the English. */
export type PolicyConfigError =
  | { key: "settings.policies.error.invalidJson"; params: { detail: string } }
  | { key: "settings.policies.error.notObject"; params?: undefined };

/** A policy config is a JSON object. Validation is shared by the textarea's
 *  change and by submit so both report the same message for the same text. */
export function validatePolicyConfig(raw: string): PolicyConfigError | null {
  const text = raw.trim();
  if (text === "") return null;
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch (reason) {
    return { key: "settings.policies.error.invalidJson", params: { detail: (reason as Error).message } };
  }
  if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) {
    return { key: "settings.policies.error.notObject" };
  }
  return null;
}

/** Read a config field as a string list; anything else reads as empty. */
export function asStringArray(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((item): item is string => typeof item === "string") : [];
}

/** Parse a comma-separated list ("git, rg") into trimmed, non-empty entries. */
export function parseListText(text: string): string[] {
  return text.split(",").map((item) => item.trim()).filter((item) => item !== "");
}