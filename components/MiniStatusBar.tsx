"use client";

import { Activity, Eye, X } from "lucide-react";
import { useT } from "@/components/LocaleProvider";
import { useAttention } from "@/hooks/useAttention";
import { runStatusText } from "@/lib/run-status-copy";

/**
 * The mini status bar: a one-line glance at the current run state in the top bar,
 * independent of the right panel so it stays visible when the panel is closed.
 * Clicking it drills down into the Run Monitor channel; the attention count comes
 * from the same source as the global bell. Hideable via ⌘⇧S (useMiniStatus).
 */
export function MiniStatusBar({ projectId, persona, runStatus, onOpenMonitor, hidden, onToggleHidden }: {
  projectId: string | undefined;
  persona?: string;
  runStatus: string;
  onOpenMonitor: () => void;
  hidden: boolean;
  onToggleHidden: () => void;
}) {
  const t = useT();
  const { pendingCount } = useAttention(projectId);

  if (hidden) {
    return (
      <button type="button" className="mini-status-restore" onClick={onToggleHidden}
        aria-label={t("topbar.miniStatus.show")} title={t("topbar.miniStatus.show")}>
        <Eye size={14} aria-hidden="true" />
      </button>
    );
  }

  const statusText = runStatus ? runStatusText(runStatus, t) : t("status.idle");
  return (
    <div className="mini-status-bar">
      <button type="button" className="mini-status-main" onClick={onOpenMonitor}
        aria-label={t("topbar.miniStatus.openAria")} title={t("topbar.miniStatus.openAria")}>
        <Activity size={13} aria-hidden="true" />
        {persona && <span className="mini-status-persona">{persona}</span>}
        <span className="mini-status-run">{statusText}</span>
        {pendingCount > 0 && (
          <span className="mini-status-attention" title={t("topbar.miniStatus.attention", { count: String(pendingCount) })}>
            {pendingCount}
          </span>
        )}
      </button>
      <button type="button" className="mini-status-hide" onClick={onToggleHidden}
        aria-label={t("topbar.miniStatus.hide")} title={t("topbar.miniStatus.hide")}>
        <X size={13} aria-hidden="true" />
      </button>
    </div>
  );
}