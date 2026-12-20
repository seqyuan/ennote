import { describe, expect, it } from "vitest";
import { HERO_TOOL_REFERENCE, addAllowedTool, allowsEveryTool } from "@/components/settings/HeroesSettings";

// The Worker's allowlist predicate (agent.allowsToolName) treats an empty
// allowedTools as "every tool is allowed". The editor must say that out loud
// instead of rendering an empty list as the safe default, and adding a name
// must not produce a duplicate or an empty entry the Worker would then count.
describe("allowsEveryTool", () => {
  it("reports the empty allowlist as allowing everything", () => {
    expect(allowsEveryTool([])).toBe(true);
  });

  it("reports a populated allowlist as restricted", () => {
    expect(allowsEveryTool(["read"])).toBe(false);
  });
});

describe("addAllowedTool", () => {
  it("appends a new name", () => {
    expect(addAllowedTool(["read"], "grep")).toEqual(["read", "grep"]);
  });

  it("trims the typed name", () => {
    expect(addAllowedTool([], "  grep  ")).toEqual(["grep"]);
  });

  it("ignores a name already on the list instead of duplicating it", () => {
    const list = ["read", "grep"];
    expect(addAllowedTool(list, "grep")).toBe(list);
  });

  it("ignores an empty or blank name", () => {
    const list = ["read"];
    expect(addAllowedTool(list, "")).toBe(list);
    expect(addAllowedTool(list, "   ")).toBe(list);
  });
});

describe("HERO_TOOL_REFERENCE", () => {
  // ask_user is allowed regardless of the list, so offering it as a checkbox
  // would promise a switch that has no effect.
  it("omits ask_user, which is always allowed", () => {
    expect(HERO_TOOL_REFERENCE).not.toContain("ask_user");
  });

  it("lists each tool once", () => {
    expect(new Set(HERO_TOOL_REFERENCE).size).toBe(HERO_TOOL_REFERENCE.length);
  });
});
