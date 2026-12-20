"use client";

import { useT } from "@/components/LocaleProvider";
import type { CatalogSkill, SkillBinding } from "./hero-model";

/**
 * Skill bindings: which Skills this Hero may load, and how each is loaded.
 *
 * Extracted from HeroesSettings for the same reason as HeroToolsField — that
 * file sits at its size budget — and it keeps the same rule the tool allowlist
 * follows: a binding the catalog no longer lists still renders, so a saved
 * binding is never silently dropped from the screen.
 */
export function HeroSkillsField({ catalog, bindings, onToggle, onMode }: {
  catalog: CatalogSkill[];
  bindings: SkillBinding[];
  onToggle: (id: string, checked: boolean) => void;
  onMode: (id: string, mode: SkillBinding["mode"]) => void;
}) {
  const t = useT();
  const rows: CatalogSkill[] = [
    ...catalog,
    ...bindings
      .filter((binding) => !catalog.some((skill) => skill.skillId === binding.id))
      .map((binding) => ({ skillId: binding.id, name: binding.id, description: "" })),
  ];

  return (
    <div className="global-hero-skills wide">
      <span>{t("settings.heroes.skills")}</span>
      {rows.length === 0 ? <p className="global-hero-hint">{t("settings.heroes.skillsEmpty")}</p> : (
        <div className="global-hero-skill-list" role="group" aria-label={t("settings.heroes.skills")}>
          {rows.map((skill) => {
            const binding = bindings.find((candidate) => candidate.id === skill.skillId);
            const checked = Boolean(binding);
            return <div key={skill.skillId} className="global-hero-skill">
              <label className="global-hero-mode"><input type="checkbox" checked={checked} onChange={(event) => onToggle(skill.skillId, event.target.checked)} />{skill.name || skill.skillId}</label>
              {checked && binding && <select value={binding.mode} aria-label={`${skill.name || skill.skillId} — ${t("settings.heroes.skillModeAria")}`} onChange={(event) => onMode(skill.skillId, event.target.value as SkillBinding["mode"])}>
                <option value="available">{t("settings.heroes.skillAvailable")}</option>
                <option value="preload">{t("settings.heroes.skillPreload")}</option>
              </select>}
            </div>;
          })}
        </div>
      )}
      <p className="global-hero-hint">{t("settings.heroes.skillsHint")}</p>
    </div>
  );
}
