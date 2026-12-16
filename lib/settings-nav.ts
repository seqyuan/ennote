import type { SettingsTab } from "@/components/settings/types";

/**
 * Rail grouping for the flat settings page. Groups are static labels, not
 * collapsible sections; search filtering drops a group when no tab survives.
 * Order here IS the rail order (and the roving-tabindex order).
 */
export const SETTINGS_NAV_GROUPS = [
  { id: "preferences", labelKey: "settings.groups.preferences", tabs: ["general"] },
  { id: "management", labelKey: "settings.groups.management", tabs: ["models", "policies", "context", "templates"] },
  { id: "extensions", labelKey: "settings.groups.extensions", tabs: ["mcp", "skills", "packs"] },
] as const satisfies readonly { id: string; labelKey: string; tabs: readonly SettingsTab[] }[];

export type SettingsNavGroup = (typeof SETTINGS_NAV_GROUPS)[number];

/** Bucket the (already search-filtered) tabs by group, dropping empty groups. */
export function groupSettingsTabs<T extends { id: SettingsTab }>(
  tabs: readonly T[],
): { group: SettingsNavGroup; tabs: T[] }[] {
  return SETTINGS_NAV_GROUPS
    .map((group) => ({ group, tabs: tabs.filter((tab) => (group.tabs as readonly SettingsTab[]).includes(tab.id)) }))
    .filter((entry) => entry.tabs.length > 0);
}