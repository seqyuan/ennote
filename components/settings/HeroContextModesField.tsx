"use client";

import { useT } from "@/components/LocaleProvider";
import { HERO_CONTEXT_MODES, nextDefaultMode, type HeroContextMode } from "./hero-model";

/**
 * Which context modes a Hero may run in, and which of them is the default.
 *
 * The default is derived, never chosen: it is the first allowed mode in
 * canonical order, so the "Default" badge cannot contradict where Runs actually
 * start. The last remaining mode cannot be unchecked — a Hero with no mode
 * could never run.
 */
export function HeroContextModesField({ allowedModes, onToggle }: {
  allowedModes: HeroContextMode[];
  onToggle: (mode: HeroContextMode, checked: boolean) => void;
}) {
  const t = useT();
  const defaultMode = nextDefaultMode(allowedModes);
  return (
    <div className="global-hero-modes wide">
      <span>{t("settings.heroes.allowedModes")}</span>
      <div role="group" aria-label={t("settings.heroes.allowedModesAria")}>
        {HERO_CONTEXT_MODES.map((mode) => {
          const checked = allowedModes.includes(mode);
          const isDefault = checked && mode === defaultMode;
          return <span key={mode} className="global-hero-mode-wrap">
            <label className="global-hero-mode"><input type="checkbox" checked={checked} disabled={checked && allowedModes.length === 1} onChange={(event) => onToggle(mode, event.target.checked)} />{t(`settings.heroes.mode.${mode}`)}</label>
            {isDefault && <span className="global-hero-default-badge">{t("settings.heroes.defaultBadge")}</span>}
          </span>;
        })}
      </div>
      <p className="global-hero-hint">{t("settings.heroes.modesHint")}</p>
    </div>
  );
}
