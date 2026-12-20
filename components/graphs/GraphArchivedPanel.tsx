"use client";

import { RotateCcw, Trash2 } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useT } from "@/components/LocaleProvider";
import { confirmAction } from "@/components/ui/confirm";
import { apiFetch } from "@/lib/worker-api.client";
import type { GraphSummary } from "./types";

/**
 * The Graph archive: Graphs taken out of the catalog and out of new Runs, with
 * the two ways back. Restore is one click; permanent deletion asks first because
 * it removes the object directory and every published revision in it.
 *
 * An archived Graph is deliberately not readable by id (the Worker resolves
 * agents/graphs/<id>), so this panel never opens an editor — it shows what the
 * archive lists and the two actions that apply.
 */
export function GraphArchivedPanel({ onError, onChanged }: {
  onError: (value: string | null) => void;
  /** Called after a restore lands, so the active catalog can refresh. */
  onChanged: () => void;
}) {
  const t = useT();
  const [rows, setRows] = useState<GraphSummary[] | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

  const load = useCallback(() => apiFetch<GraphSummary[]>("/v1/graphs?archived=1")
    .then((next) => setRows(next))
    .catch((reason: unknown) => { setRows([]); onError((reason as Error).message); }), [onError]);

  useEffect(() => { void load(); }, [load]);

  const restore = async (id: string) => {
    setBusy(id);
    try {
      await apiFetch(`/v1/graphs/${encodeURIComponent(id)}/restore`, { method: "POST" });
      onError(null);
      onChanged();
      await load();
    } catch (reason) {
      onError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  };

  const remove = async (row: GraphSummary) => {
    if (!(await confirmAction({
      title: t("graph.delete.title", { name: row.name }),
      description: t("graph.delete.body"),
      confirmLabel: t("graph.delete.confirm"),
      tone: "danger",
    }))) return;
    setBusy(row.id);
    try {
      await apiFetch(`/v1/graphs/${encodeURIComponent(row.id)}`, { method: "DELETE" });
      onError(null);
      await load();
    } catch (reason) {
      onError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  };

  if (rows === null) return <div className="graph-loading">{t("graph.loading")}</div>;
  return (
    <div className="graph-archived" role="list" aria-label={t("graph.archived.aria")}>
      {rows.length === 0 && <div className="graph-empty-state">{t("graph.archived.empty")}</div>}
      {rows.map((row) => (
        <div key={row.id} role="listitem" className="graph-archived-row">
          <span><strong>{row.name}</strong><code>{row.id}</code></span>
          <button type="button" disabled={busy === row.id} onClick={() => void restore(row.id)} aria-label={t("graph.archived.restoreAria", { name: row.name })}>
            <RotateCcw size={14} /> {t("graph.archived.restore")}
          </button>
          <button type="button" disabled={busy === row.id} onClick={() => void remove(row)} aria-label={t("graph.archived.deleteAria", { name: row.name })}>
            <Trash2 size={14} /> {t("graph.archived.deleteForever")}
          </button>
        </div>
      ))}
    </div>
  );
}