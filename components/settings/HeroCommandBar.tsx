"use client";

import { ArrowLeft, Check, Loader2, Pencil } from "lucide-react";
import { useT } from "@/components/LocaleProvider";
import type { HeroSaveState } from "./hero-model";

/**
 * The Hero editor's command bar: Back, the name/path, and the state-dependent
 * actions (Create for a draft; the conflict trio; the save indicator; Publish
 * and Archive for a saved Hero).
 *
 * Extracted from HeroesSettings so that file keeps headroom in its size budget
 * for the builder wiring. Purely presentational — every action and every piece
 * of state is handed in, so the create/save/conflict decisions stay in one place.
 */
export function HeroCommandBar({ name, path, isDraft, canCreate, busy, conflict, saveState, onBack, onCreate, onShowDiff, onOverwrite, onReload, onPublish, onExport, onArchive }: {
  name: string;
  path?: string;
  isDraft: boolean;
  canCreate: boolean;
  busy: "loading" | "saving" | "creating" | "publishing" | null;
  conflict: boolean;
  saveState: HeroSaveState;
  onBack: () => void;
  onCreate: () => void;
  onShowDiff: () => void;
  onOverwrite: () => void;
  onReload: () => void;
  onPublish: () => void;
  onExport: () => void;
  onArchive: () => void;
}) {
  const t = useT();
  return (
    <header className="global-hero-commandbar">
      <button type="button" className="global-hero-back" onClick={onBack}><ArrowLeft size={17} /> {t("settings.heroes.back")}</button>
      <div><strong>{name || t("settings.heroes.newHero")}</strong>{!isDraft && path && <code>{path}</code>}</div>
      <div className="global-hero-command-actions">
        {isDraft ? <>
          <span className="is-dirty"><Pencil size={14} /> {t("settings.heroes.unsaved")}</span>
          <button type="button" onClick={onCreate} disabled={busy === "creating" || !canCreate}>{busy === "creating" ? t("settings.heroes.creating") : t("settings.heroes.create")}</button>
        </> : conflict ? <>
          <span className="hero-conflict-state">{t("settings.heroes.fileChanged")}</span>
          <button type="button" onClick={onShowDiff}>{t("settings.heroes.diff")}</button>
          <button type="button" onClick={onOverwrite}>{t("settings.heroes.keepMine")}</button>
          <button type="button" onClick={onReload}>{t("settings.heroes.reload")}</button>
        </> : saveState === "saving" ? <span className="is-saving"><Loader2 className="spin" size={14} /> {t("settings.heroes.saving")}</span>
          : saveState === "unsaved" ? <span className="is-dirty"><Pencil size={14} /> {t("settings.heroes.unsaved")}</span>
          : <span><Check size={14} /> {t("settings.heroes.saved")}</span>}
        {!isDraft && <button type="button" onClick={onPublish} disabled={Boolean(busy) || conflict}>{busy === "publishing" ? t("settings.heroes.publishing") : t("settings.heroes.publish")}</button>}
        {!isDraft && <button type="button" className="is-secondary" onClick={onExport} disabled={Boolean(busy) || conflict}>{t("settings.heroes.export")}</button>}
        {!isDraft && <button type="button" className="is-secondary" onClick={onArchive} disabled={Boolean(busy) || conflict}>{t("settings.heroes.archive")}</button>}
      </div>
    </header>
  );
}
