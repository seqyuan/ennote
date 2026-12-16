import { describe, expect, it } from "vitest";
import { SETTINGS_NAV_GROUPS, groupSettingsTabs } from "@/lib/settings-nav";
import type { SettingsTab } from "@/components/settings/types";

const ALL: SettingsTab[] = ["general", "models", "policies", "context", "templates", "mcp", "skills", "packs"];

describe("settings nav groups", () => {
  it("covers every tab exactly once, in rail order", () => {
    const grouped = SETTINGS_NAV_GROUPS.flatMap((g) => g.tabs);
    expect(grouped).toEqual(ALL);
  });

  it("keeps visible tabs in order and drops empty groups", () => {
    const visible = [{ id: "models" as const }, { id: "skills" as const }];
    const groups = groupSettingsTabs(visible);
    expect(groups.map((g) => g.group.id)).toEqual(["management", "extensions"]);
    expect(groups[0].tabs.map((t) => t.id)).toEqual(["models"]);
    expect(groups[1].tabs.map((t) => t.id)).toEqual(["skills"]);
  });

  it("returns no groups for an empty rail (search matched nothing)", () => {
    expect(groupSettingsTabs([])).toEqual([]);
  });
});