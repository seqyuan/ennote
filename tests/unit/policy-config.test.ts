import { describe, expect, it } from "vitest";

import {
  DEFAULT_POLICY_CONFIGS, KNOWN_TOOL_NAMES, POLICY_MODES,
  asStringArray, defaultPolicyConfig, parseListText, policyConfigToText, validatePolicyConfig,
} from "@/lib/policy-config";

// The Worker owns the schema (internal/store/policies.go validatePolicyConfig,
// strict decode). These tests pin the UI's mirror of it: the legal modes per
// kind, the starting configs, and the structured↔JSON round trip. If the
// Worker's validation changes, this mirror must change with it.
describe("policy modes mirror the Worker validation", () => {
  it("tool accepts exactly the five legal modes", () => {
    expect([...POLICY_MODES.tool]).toEqual(["allow_existing_behavior", "restricted", "discuss", "ask", "auto"]);
  });

  it("turn accepts fixed_model and context_upgrade only", () => {
    expect([...POLICY_MODES.turn]).toEqual(["fixed_model", "context_upgrade"]);
  });

  it("vision accepts reject, route, describe only", () => {
    expect([...POLICY_MODES.vision]).toEqual(["reject", "route", "describe"]);
  });

  it("every default config uses a legal mode for its kind", () => {
    for (const kind of ["tool", "turn", "vision"] as const) {
      expect(POLICY_MODES[kind]).toContain(DEFAULT_POLICY_CONFIGS[kind].mode);
    }
  });
});

describe("default configs", () => {
  it("match the configs the raw-JSON editor pre-filled", () => {
    expect(defaultPolicyConfig("tool")).toEqual({
      mode: "restricted", allowedTools: ["read", "ls", "grep", "find"],
      allowedExecutables: ["git", "rg"], maxTimeoutSeconds: 300,
    });
    expect(defaultPolicyConfig("turn")).toEqual({ mode: "context_upgrade", threshold: 0.7, candidateModelProfileIds: [] });
    expect(defaultPolicyConfig("vision")).toEqual({ mode: "reject", maxImageBytes: 10485760, maxPixels: 40000000 });
  });

  it("returns a fresh object so an edit cannot mutate the shared default", () => {
    const first = defaultPolicyConfig("tool");
    (first.allowedTools as string[]).push("bash");
    expect(defaultPolicyConfig("tool").allowedTools).toEqual(["read", "ls", "grep", "find"]);
  });

  it("lists the builtin registry's tool names", () => {
    expect(KNOWN_TOOL_NAMES).toContain("read");
    expect(KNOWN_TOOL_NAMES).toContain("bash");
    expect(KNOWN_TOOL_NAMES).toContain("web_fetch");
    expect(new Set(KNOWN_TOOL_NAMES).size).toBe(KNOWN_TOOL_NAMES.length);
  });
});

describe("structured ↔ JSON synchronization", () => {
  it("round-trips a config through the advanced view without loss", () => {
    const config = { ...defaultPolicyConfig("tool"), deniedSubcommands: { git: ["push"] }, allowPipes: true };
    const text = policyConfigToText(config);
    expect(validatePolicyConfig(text)).toBeNull();
    expect(JSON.parse(text)).toEqual(config);
  });

  it("preserves fields the structured controls do not cover", () => {
    const config = { mode: "restricted", redactPatterns: ["secret"], maxInlineToolResultBytes: 4096 };
    expect(JSON.parse(policyConfigToText(config))).toEqual(config);
  });

  it("flags an invalid JSON draft instead of silently accepting it", () => {
    expect(validatePolicyConfig('{"mode":}')).toMatchObject({ key: "settings.policies.error.invalidJson" });
    expect(validatePolicyConfig("[]")).toEqual({ key: "settings.policies.error.notObject" });
  });
});

describe("list helpers", () => {
  it("parses comma-separated executables into trimmed entries", () => {
    expect(parseListText("git, rg , ")).toEqual(["git", "rg"]);
    expect(parseListText("")).toEqual([]);
  });

  it("reads non-array or mixed values as a string list safely", () => {
    expect(asStringArray(["read", 5, "ls"])).toEqual(["read", "ls"]);
    expect(asStringArray(undefined)).toEqual([]);
    expect(asStringArray("read")).toEqual([]);
  });
});