"use client";

import { useCallback, useEffect, useState } from "react";
import { miniStatusKey, parseMiniStatus, serializeMiniStatus } from "@/lib/mini-status";
import type { PanelChannel } from "@/lib/right-panel-channels";

function readHidden(projectId: string | null): boolean {
  if (!projectId) return false;
  try {
    return parseMiniStatus(window.localStorage.getItem(miniStatusKey(projectId))).hidden;
  } catch {
    return false;
  }
}

/**
 * The mini status bar's hidden preference for one Project, plus the ⌘⇧S /
 * Ctrl+Shift+S toggle. The preference survives a reload per Project.
 *
 * Hidden is derived from storage during render (an override holds the current
 * Project's last toggle), so a Project switch re-reads without a setState-in-effect
 * cascade. The shortcut is the first global binding, registered on window.
 */
export function useMiniStatus(projectId: string | null): { hidden: boolean; toggle: () => void } {
  const [override, setOverride] = useState<{ project: string | null; hidden: boolean } | null>(null);
  const hidden = override && override.project === projectId ? override.hidden : readHidden(projectId);

  const toggle = useCallback(() => {
    const next = !hidden;
    setOverride({ project: projectId, hidden: next });
    if (projectId) {
      try {
        window.localStorage.setItem(miniStatusKey(projectId), serializeMiniStatus({ hidden: next }));
      } catch { /* storage unavailable: the toggle still works for this visit */ }
    }
  }, [projectId, hidden]);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key.toLowerCase() !== "s" || !event.shiftKey || event.altKey) return;
      if (!event.metaKey && !event.ctrlKey) return;
      event.preventDefault();
      toggle();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [toggle]);

  return { hidden, toggle };
}

/** The TopBar miniStatus prop bundle: hidden preference + persona + run status +
 * the drill-down that opens the Run Monitor. Kept here so AppShell stays within
 * its layer budget. */
export function useMiniStatusProps(
  composer: { heroes: { id: string; handle: string }[]; selectedHeroId: string | null },
  runStatus: string,
  panel: { openChannel: (channel: PanelChannel) => void },
  openPanel: () => void,
  projectId: string | undefined,
) {
  const { hidden, toggle } = useMiniStatus(projectId ?? null);
  const hero = composer.heroes.find((candidate) => candidate.id === composer.selectedHeroId);
  return {
    projectId,
    persona: hero ? `@${hero.handle}` : undefined,
    runStatus,
    hidden,
    onToggleHidden: toggle,
    onOpenMonitor: () => { openPanel(); panel.openChannel("monitor"); },
  };
}