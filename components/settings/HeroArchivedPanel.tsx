"use client";

import { RotateCcw, Trash2 } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useT } from "@/components/LocaleProvider";
import { apiFetch } from "@/lib/worker-api.client";
import { HeroConfirmDialog } from "./HeroDialogs";
import type { HeroSummary } from "./hero-model";

/**
 * The archive: Heroes taken out of the composer and out of new Runs, with the
 * two ways back. Restore is one click; permanent deletion asks first, because
 * it removes the object directory and every published revision in it.
 *
 * An archived Hero is deliberately not readable by handle (the Worker resolves
 * agents/heroes/<handle>), so this panel never opens an editor — it shows what
 * the archive lists and the two actions that apply.
 */
export function HeroArchivedPanel({ onError, onChanged }: {
  onError: (value: string | null) => void;
  /** Called after a restore or delete lands, so the active catalog can refresh. */
  onChanged: () => void;
}) {
  const t = useT();
  const [rows, setRows] = useState<HeroSummary[] | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [confirming, setConfirming] = useState<HeroSummary | null>(null);

  const load = useCallback(() => apiFetch<HeroSummary[]>("/v1/global-heroes?archived=1")
    .then((next) => setRows(next))
    .catch((reason: unknown) => { setRows([]); onError((reason as Error).message); }), [onError]);

  // The fetch resolves outside the effect body, so the rows arrive as a normal
  // state update rather than a cascading render inside the effect.
  useEffect(() => { void load(); }, [load]);

  const restore = async (id: string) => {
    setBusy(id);
    try {
      await apiFetch(`/v1/global-heroes/${encodeURIComponent(id)}/restore`, { method: "POST" });
      onError(null);
      onChanged();
      await load();
    } catch (reason) {
      onError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  };

  const remove = async (id: string) => {
    setConfirming(null);
    setBusy(id);
    try {
      await apiFetch(`/v1/global-heroes/${encodeURIComponent(id)}`, { method: "DELETE" });
      onError(null);
      await load();
    } catch (reason) {
      onError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  };

  if (rows === null) return <div className="heroes-empty">{t("settings.heroes.loading")}</div>;
  return (
    <div className="hero-archived" role="list" aria-label={t("settings.heroes.archivedListAria")}>
      {rows.length === 0 && <div className="heroes-empty">{t("settings.heroes.archivedEmpty")}</div>}
      {rows.map((row) => <div key={row.id} role="listitem" className="hero-archived-row">
        <span><strong>{row.name}</strong><code>{row.id}</code></span>
        <button type="button" disabled={busy === row.id} onClick={() => void restore(row.id)} aria-label={t("settings.heroes.restoreAria", { name: row.name })}>
          <RotateCcw size={14} /> {t("settings.heroes.restore")}
        </button>
        <button type="button" disabled={busy === row.id} onClick={() => setConfirming(row)} aria-label={t("settings.heroes.deleteAria", { name: row.name })}>
          <Trash2 size={14} /> {t("settings.heroes.deleteForever")}
        </button>
      </div>)}
      {confirming && <HeroConfirmDialog
        title={t("settings.heroes.deleteTitle", { name: confirming.name })}
        body={t("settings.heroes.deleteBody", { id: confirming.id })}
        confirmLabel={t("settings.heroes.deleteConfirm")}
        destructive
        onConfirm={() => void remove(confirming.id)}
        onCancel={() => setConfirming(null)}
      />}
    </div>
  );
}
