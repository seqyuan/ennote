/** The mini status bar's per-Project hidden preference, persisted in localStorage.
 * Pure parse/serialize so the storage rule is testable without a window. */

export interface MiniStatusPreference {
  hidden: boolean;
}

export function miniStatusKey(projectId: string): string {
  return `ennote:mini-status:v1:${projectId}`;
}

export function emptyMiniStatus(): MiniStatusPreference {
  return { hidden: false };
}

/** A malformed or foreign payload falls back to visible: a bad write must not
 * permanently hide the bar with no way to know why. */
export function parseMiniStatus(raw: string | null): MiniStatusPreference {
  if (raw === null) return emptyMiniStatus();
  try {
    const parsed = JSON.parse(raw) as Partial<MiniStatusPreference>;
    return { hidden: parsed.hidden === true };
  } catch {
    return emptyMiniStatus();
  }
}

export function serializeMiniStatus(preference: MiniStatusPreference): string {
  return JSON.stringify({ hidden: preference.hidden === true });
}