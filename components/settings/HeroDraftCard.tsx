"use client";

import { useEffect, useMemo, useState } from "react";
import { useT } from "@/components/LocaleProvider";
import type { components } from "@/lib/worker-api.gen";
import { canContinue, mergeCardEdits, seedDraftFromProposal, type HeroCardEdits } from "./hero-builder-model";
import type { HeroDocument } from "./hero-model";

type HeroBuilderProposal = components["schemas"]["HeroBuilderProposal"];
type HeroBuilderDiagnostic = components["schemas"]["HeroBuilderDiagnostic"];

function DiagnosticRows({ items, tone }: { items: HeroBuilderDiagnostic[]; tone: "blocked" | "reported" }) {
  const t = useT();
  if (items.length === 0) return null;
  return (
    <div className={`hero-builder-diagnostics is-${tone}`} role={tone === "blocked" ? "alert" : "status"}>
      <strong>{t(tone === "blocked" ? "settings.heroes.builder.blocked" : "settings.heroes.builder.reported")}</strong>
      {items.map((item, index) => <div key={`${item.code}.${item.field ?? ""}.${index}`} className="hero-builder-diagnostic">
        <span>{t(`settings.heroes.builder.diag.${item.code}`)}</span>
        {item.message && <small>{item.message}</small>}
      </div>)}
    </div>
  );
}

/**
 * The draft a Hero Builder turn produced: a summary of the configuration, the
 * server's findings, and the two actions — edit the draft in place, or continue
 * into the full form. Continue is gated on the server's blockers plus the fields
 * the form needs to create; reported and publish findings inform but never gate.
 *
 * The parent keys this by proposal id, so each new turn starts a fresh card and
 * the author's prior hand edits (already folded into the new proposal by the
 * Worker) are not applied twice.
 */
export function HeroDraftCard({ proposal, busy, onContinue, onDocumentChange }: {
  proposal: HeroBuilderProposal;
  busy: boolean;
  onContinue: (document: HeroDocument) => void;
  /** Reports the effective (hand-edited) document so the next turn can carry it
   *  as prompt context. Writes a ref in the parent; never triggers a render. */
  onDocumentChange?: (document: HeroDocument) => void;
}) {
  const t = useT();
  const [editing, setEditing] = useState(false);
  const [edits, setEdits] = useState<HeroCardEdits>({});
  const base = useMemo(() => seedDraftFromProposal(proposal.document), [proposal.document]);
  const document = mergeCardEdits(base, edits);
  const blockers = proposal.diagnostics;
  const continueEnabled = canContinue(document, blockers, busy);
  const publish = proposal.publishDiagnostics ?? [];

  useEffect(() => { onDocumentChange?.(document); }, [document, onDocumentChange]);

  const setField = (field: keyof HeroCardEdits) => (event: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) =>
    setEdits((current) => ({ ...current, [field]: event.target.value }));

  return (
    <article className="hero-draft-card">
      <header><strong>{document.name || t("settings.heroes.builder.draft")}</strong><span>{t("settings.heroes.builder.draft")}</span></header>
      {editing ? (
        <div className="hero-draft-edit">
          <label>{t("settings.heroes.builder.name")}<input value={document.name} onChange={setField("name")} /></label>
          <label>{t("settings.heroes.builder.description")}<input value={document.description} onChange={setField("description")} /></label>
          <label>{t("settings.heroes.builder.handle")}<input value={document.handle} onChange={setField("handle")} /></label>
          <label>{t("settings.heroes.builder.prompt")}<textarea rows={6} value={document.prompt} onChange={setField("prompt")} /></label>
        </div>
      ) : (
        <div className="hero-draft-body">
          {document.description && <p>{document.description}</p>}
          <div className="hero-draft-meta">
            <code>{document.authority}</code>
            <code>{t(`permission.${document.permissionCeiling}`)}</code>
            {document.allowedTools.map((tool) => <code key={tool}>{tool}</code>)}
          </div>
          <span className="global-hero-hint">{t("settings.heroes.builder.prompt")}</span>
          <pre>{document.prompt}</pre>
        </div>
      )}
      <DiagnosticRows items={blockers} tone="blocked" />
      <DiagnosticRows items={proposal.reportedDiagnostics ?? []} tone="reported" />
      {publish.length > 0 && <div className="hero-builder-diagnostics is-reported" role="status">
        <strong>{t("settings.heroes.builder.publishBlocked")}</strong>
        {publish.map((item, index) => <div key={`${item.code}.${index}`} className="hero-builder-diagnostic"><span>{t(`settings.heroes.builder.diag.${item.code}`)}</span>{item.message && <small>{item.message}</small>}</div>)}
      </div>}
      {!publish.length && proposal.publishDiagnosticsUnavailable && <p className="global-hero-hint">{t("settings.heroes.builder.publishUnavailable")}</p>}
      <footer>
        <span className="global-hero-hint">{t("settings.heroes.builder.draftHint")}</span>
        <div>
          <button type="button" onClick={() => setEditing((value) => !value)}>{editing ? t("settings.heroes.builder.doneEditing") : t("settings.heroes.builder.edit")}</button>
          <button type="button" className="hero-draft-continue" disabled={!continueEnabled} onClick={() => onContinue(document)}>
            {t("settings.heroes.builder.continue")}
          </button>
        </div>
      </footer>
    </article>
  );
}
