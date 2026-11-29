"use client";

import { AlertTriangle, Plus } from "lucide-react";
import type { GraphSummary } from "@/components/graphs/types";
import { useT } from "@/components/LocaleProvider";

export function GraphTabs({ graphs, selected, onSelect, onAdd }: {
  graphs: GraphSummary[];
  selected: string | null;
  onSelect: (id: string) => void;
  onAdd: () => void;
}) {
  const t = useT();
  return (
    <div className="graph-tabs-row">
      <div className="graph-tabs" role="tablist" aria-label={t("graph.tabs.aria")}>
        {graphs.map((graph) => (
          <button
            key={graph.id}
            type="button"
            role="tab"
            aria-selected={selected === graph.id}
            className="graph-tab"
            onClick={() => onSelect(graph.id)}
          >
            <span>{graph.name}</span>
            {graph.error && <span title={graph.error} aria-label={graph.error} role="img"><AlertTriangle size={12} aria-hidden="true" /></span>}
          </button>
        ))}
      </div>
      <button type="button" className="graph-add-tab" onClick={onAdd} aria-label={t("graph.tabs.addAria")} title={t("graph.tabs.addAria")}>
        <Plus size={18} />
      </button>
    </div>
  );
}
