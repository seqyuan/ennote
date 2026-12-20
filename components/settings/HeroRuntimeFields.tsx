"use client";

import { useT } from "@/components/LocaleProvider";
import type { ModelOption } from "@/components/graphs/types";
import { HeroSkillsField } from "./HeroSkillsField";
import { PERMISSION_CEILINGS, type CatalogSkill, type HeroDocument, type SkillBinding, type ThinkingEffort } from "./hero-model";

/**
 * The runtime section of the Hero form: model, thinking effort, permission
 * ceiling, and Skill bindings.
 *
 * Extracted from HeroesSettings to keep that file inside its size budget. Every
 * control here is a structured change, so they all commit through onSave (the
 * editor's updateAndSave) rather than the blur-commit text path.
 */
export function HeroRuntimeFields({ document, options, skills, modelUnavailable, onSave, onToggleSkill, onSkillMode }: {
  document: HeroDocument;
  options: ModelOption[];
  skills: CatalogSkill[];
  modelUnavailable: boolean;
  onSave: (update: (document: HeroDocument) => HeroDocument) => void;
  onToggleSkill: (id: string, checked: boolean) => void;
  onSkillMode: (id: string, mode: SkillBinding["mode"]) => void;
}) {
  const t = useT();
  return (
    <section><h3>{t("settings.heroes.runtime")}</h3><div className="global-hero-grid">
      <label className="wide">{t("settings.heroes.model")}<select value={document.model.ref} onChange={(event) => onSave((d) => ({ ...d, model: { ...d.model, ref: event.target.value } }))}>
        {/* The stored ref may have left the catalog. Show it as unavailable
          instead of letting the select fall back to the first option. */}
        {modelUnavailable && <option value={document.model.ref} disabled>{t("settings.heroes.modelUnavailableOption", { ref: document.model.ref })}</option>}
        {options.map((option) => <option key={option.ref} value={option.ref}>{option.label} · {option.ref}</option>)}
      </select><span className="global-hero-hint">{t("settings.heroes.modelHint")}</span></label>
      {modelUnavailable && <span className="global-hero-hint is-invalid wide">{t("settings.heroes.modelUnavailableHint")}</span>}
      <label>{t("settings.heroes.thinking")}<select value={document.model.thinkingEffort} onChange={(event) => onSave((d) => ({ ...d, model: { ...d.model, thinkingEffort: event.target.value as ThinkingEffort } }))}>{(["default", "low", "medium", "high"] as const).map((effort) => <option key={effort}>{effort}</option>)}</select><span className="global-hero-hint">{t("settings.heroes.thinkingHint")}</span></label>
      {/* Ordered by strictness, and labelled with the same names the composer chip
        uses: a Hero's ceiling and a Run's mode are the same three values. Toggle
        buttons, not a radio group: each is tabbable, so no arrow-key handler is
        owed to the pattern. The chosen mode's behaviour is spelled out below. */}
      <div className="global-hero-ceiling" role="group" aria-label={t("settings.heroes.permissionCeiling")}>
        <span>{t("settings.heroes.permissionCeiling")}</span>
        <div className="global-hero-ceiling-segments">
          {PERMISSION_CEILINGS.map((mode) => <button key={mode} type="button" aria-pressed={document.permissionCeiling === mode} onClick={() => onSave((d) => ({ ...d, permissionCeiling: mode }))}>{t(`permission.${mode}`)}</button>)}
        </div>
        <p className="global-hero-hint">{t(`permission.${document.permissionCeiling}.description`)}</p>
      </div>
      <HeroSkillsField catalog={skills} bindings={document.skills} onToggle={onToggleSkill} onMode={onSkillMode} />
    </div></section>
  );
}
