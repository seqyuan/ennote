"use client";

import { useState } from "react";
import { useT } from "@/components/LocaleProvider";
import { HERO_TOOL_REFERENCE, allowsEveryTool, addAllowedTool } from "./hero-model";

/**
 * The tool allowlist editor.
 *
 * Split out of HeroesSettings to keep that file inside its size budget; the
 * document stays the source of truth — every change is handed straight back.
 *
 * Two facts drive the layout: an empty list means every tool is allowed (see
 * agent.allowsToolName), so the row warns instead of showing "nothing" as the
 * safe default; and a name the registry does not know is still shown, because a
 * saved binding must never be silently hidden from the person who can undo it.
 */
export function HeroToolsField({ allowedTools, onToggle, onAdd }: {
  allowedTools: string[];
  onToggle: (name: string, checked: boolean) => void;
  onAdd: (name: string) => void;
}) {
  const t = useT();
  const [draft, setDraft] = useState("");
  const extra = allowedTools.filter((name) => !(HERO_TOOL_REFERENCE as readonly string[]).includes(name));
  const rows: { name: string; known: boolean }[] = [
    ...HERO_TOOL_REFERENCE.map((name) => ({ name, known: true })),
    ...extra.map((name) => ({ name, known: false })),
  ];

  return (
    <div className="global-hero-tools wide">
      <span>{t("settings.heroes.allowedTools")}</span>
      {allowsEveryTool(allowedTools)
        ? <p className="global-hero-hint is-invalid">{t("settings.heroes.toolsEmpty")}</p>
        : <p className="global-hero-hint">{t("settings.heroes.toolsHint")}</p>}
      <div className="global-hero-tool-list" role="group" aria-label={t("settings.heroes.allowedTools")}>
        {rows.map((tool) => <div key={tool.name} className="global-hero-tool">
          <label className="global-hero-mode"><input type="checkbox" checked={allowedTools.includes(tool.name)} onChange={(event) => onToggle(tool.name, event.target.checked)} /><code>{tool.name}</code></label>
          <span className="global-hero-hint">{tool.known ? t(`settings.heroes.tool.${tool.name}`) : t("settings.heroes.toolCustom")}</span>
        </div>)}
      </div>
      <div className="global-hero-tool-add">
        <input value={draft} onChange={(event) => setDraft(event.target.value)} placeholder={t("settings.heroes.toolAddPlaceholder")} aria-label={t("settings.heroes.toolAddPlaceholder")} />
        <button type="button" onClick={() => { setDraft(""); onAdd(addAllowedTool([], draft)[0] ?? ""); }} disabled={!draft.trim()}>{t("settings.heroes.toolAdd")}</button>
      </div>
    </div>
  );
}
