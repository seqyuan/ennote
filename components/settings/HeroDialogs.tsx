"use client";

import { useT } from "@/components/LocaleProvider";
import type { HeroFieldDiff } from "./hero-model";

/**
 * The two overlays the Hero editor raises: the way out of an unsaved draft, and
 * the field-level diff behind a refused save.
 *
 * They live here rather than inline in HeroesSettings so that file stays inside
 * its size budget; both are presentational — the caller owns the state and the
 * actions, which keeps the "my edits are never dropped without being asked"
 * decision in one place.
 */

/** A two-button confirmation, used for the archive and permanent-delete steps. */
export function HeroConfirmDialog({ title, body, confirmLabel, destructive = false, onConfirm, onCancel }: {
  title: string;
  body: string;
  confirmLabel: string;
  destructive?: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const t = useT();
  return (
    <div className="hero-leave-dialog" role="dialog" aria-modal="true" aria-label={title}>
      <div>
        <strong>{title}</strong>
        <p>{body}</p>
        <footer>
          <button type="button" onClick={onCancel}>{t("settings.heroes.cancel")}</button>
          <button type="button" className={destructive ? "is-destructive" : undefined} onClick={onConfirm}>{confirmLabel}</button>
        </footer>
      </div>
    </div>
  );
}

/** Leaving a draft discards what was typed; nothing else holds a copy. */
export function HeroLeaveDialog({ onKeepEditing, onDiscard }: {
  onKeepEditing: () => void;
  onDiscard: () => void;
}) {
  const t = useT();
  return (
    <div className="hero-leave-dialog" role="dialog" aria-modal="true" aria-label={t("settings.heroes.discardDraftTitle")}>
      <div>
        <strong>{t("settings.heroes.discardDraftTitle")}</strong>
        <p>{t("settings.heroes.discardDraftBody")}</p>
        <footer>
          <button type="button" onClick={onKeepEditing}>{t("settings.heroes.keepEditing")}</button>
          <button type="button" className="is-destructive" onClick={onDiscard}>{t("settings.heroes.discardDraft")}</button>
        </footer>
      </div>
    </div>
  );
}

/** One row per field that actually differs between the screen and the file. */
export function HeroDiffDialog({ rows, onClose }: {
  rows: HeroFieldDiff[];
  onClose: () => void;
}) {
  const t = useT();
  return (
    <div className="hero-conflict-dialog" role="dialog" aria-modal="true" aria-label={t("settings.heroes.diffDialogAria")}>
      <header><strong>{t("settings.heroes.fieldDiff")}</strong><button type="button" onClick={onClose}>{t("settings.heroes.close")}</button></header>
      <div className="hero-diff-body">
        {rows.length === 0
          ? <p className="global-hero-hint">{t("settings.heroes.diffIdentical")}</p>
          : rows.map((row) => <div key={row.field} className="hero-diff-row">
            <code>{row.field}</code>
            <span className="hero-diff-mine">{row.mine === "" ? t("settings.heroes.diffEmpty") : row.mine}</span>
            <span className="hero-diff-disk">{row.disk === "" ? t("settings.heroes.diffEmpty") : row.disk}</span>
          </div>)}
      </div>
      <div className="hero-diff-legend"><span>{t("settings.heroes.localEdits")}</span><span>{t("settings.heroes.fileOnDisk")}</span></div>
    </div>
  );
}
