"use client";

import { Bot, FileText, Plus, Search } from "lucide-react";
import { useT } from "@/components/LocaleProvider";
import { HeroArchivedPanel } from "./HeroArchivedPanel";
import type { HeroSummary } from "./hero-model";

/**
 * The Hero catalog aside: the add button, the Current/Archived filter, and either
 * the archived list or the searchable active list.
 *
 * Extracted from HeroesSettings to keep that file inside its size budget. Purely
 * presentational — every action is handed in, so the selection/filter decisions
 * stay in one place.
 */
export function HeroCatalogList({ count, archived, query, visible, selected, onAdd, onFilterActive, onFilterArchived, onQuery, onOpen, onError, onChanged }: {
  count: number;
  archived: boolean;
  query: string;
  visible: HeroSummary[];
  selected: string | null;
  onAdd: () => void;
  onFilterActive: () => void;
  onFilterArchived: () => void;
  onQuery: (value: string) => void;
  onOpen: (id: string) => void;
  onError: (value: string | null) => void;
  onChanged: () => void;
}) {
  const t = useT();
  return (
    <aside className="global-heroes-list">
      <header><div><strong>{t("settings.heroes.catalog")}</strong><span>{t("settings.heroes.globalCount", { count })}</span></div><button type="button" onClick={onAdd} aria-label={t("settings.heroes.addAria")}><Plus size={18} /></button></header>
      <div className="heroes-filter" role="group" aria-label={t("settings.heroes.listFilterAria")}>
        <button type="button" aria-pressed={!archived} onClick={onFilterActive}>{t("settings.heroes.filterActive")}</button>
        <button type="button" aria-pressed={archived} onClick={onFilterArchived}>{t("settings.heroes.filterArchived")}</button>
      </div>
      {archived
        ? <HeroArchivedPanel onError={onError} onChanged={onChanged} />
        : <>
          <label className="global-hero-search"><Search size={15} /><input value={query} onChange={(event) => onQuery(event.target.value)} placeholder={t("settings.heroes.searchPlaceholder")} /></label>
          <div role="listbox" aria-label={t("settings.heroes.listAria")}>
            {visible.map((hero) => <button key={hero.id} type="button" role="option" aria-selected={selected === hero.id} onClick={() => onOpen(hero.id)}><Bot size={17} /><span><strong>{hero.name}</strong><code>{hero.id}</code>{hero.error && <small>{hero.error}</small>}</span><FileText size={14} /></button>)}
            {visible.length === 0 && <div className="heroes-empty">{t("settings.heroes.empty")}</div>}
          </div>
        </>}
    </aside>
  );
}
