"use client";

import { confirmAction } from "@/components/ui/confirm";
import type { FlowParallelism } from "@/components/graphs/types";
import { useT } from "@/components/LocaleProvider";

// Enabling worktree isolation merges writer branches into the user's git HEAD, so
// it is gated by a danger-tone confirm; disabling needs no ceremony. The panel
// constructs a complete parallelism object (preserving max and the disjoint-writers
// opt-in) and hands it to the editor, whose enqueue is the only write path.
export function GraphParallelism({ parallelism, busy, onChange }: {
  parallelism: FlowParallelism | undefined;
  busy: boolean;
  onChange: (next: FlowParallelism) => void;
}) {
  const t = useT();
  const isolationOn = parallelism?.isolation === "worktree";
  const toggle = async () => {
    const enabling = !isolationOn;
    if (enabling && !(await confirmAction({
      title: t("graph.parallelism.isolationConfirm.title"),
      description: t("graph.parallelism.isolationConfirm.description"),
      confirmLabel: t("graph.parallelism.isolationConfirm.confirm"),
      tone: "danger",
    }))) return;
    onChange({
      max: parallelism?.max ?? 10,
      allowDisjointWriters: parallelism?.allowDisjointWriters ?? false,
      isolation: enabling ? "worktree" : "",
    });
  };
  return (
    <div className="graph-parallelism">
      <span className="graph-parallelism-title">{t("graph.parallelism.heading")}</span>
      <label className="graph-parallelism-toggle">
        <input type="checkbox" checked={isolationOn} disabled={busy} onChange={() => void toggle()} />
        {t("graph.parallelism.isolation")}
      </label>
      <p className="graph-parallelism-hint">{t("graph.parallelism.isolationHint")}</p>
      <p className="graph-parallelism-hint">{t("graph.parallelism.nonGitHint")}</p>
    </div>
  );
}