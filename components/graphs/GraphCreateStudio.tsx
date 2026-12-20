"use client";

import { ChevronDown, ChevronRight, Plus, Sparkles, Workflow } from "lucide-react";
import { useState } from "react";
import { useT } from "@/components/LocaleProvider";
import { apiFetch } from "@/lib/worker-api.client";
import { GRAPH_TEMPLATES, graphTemplateSeedOps, type GraphTemplate } from "./graph-templates";
import type { GraphDetail, ModelOption } from "./types";

// Mirrors the Worker's CreateGraphDefinition default budget, shown in the
// template preview so the author knows what a created Graph starts with.
const DEFAULT_GRAPH_BUDGET = 200000;

type Mode = "blank" | "template" | "ai";

/**
 * The Graph creation studio: choose a starting point (Builder, blank, template),
 * then name the Graph and create it. A template seeds its Task DAG (and a
 * Graph-local Hero per Task) through the same PATCH the editor uses; the Builder
 * path creates an empty Graph and lands in the editor's Builder pane.
 *
 * Self-contained on purpose: it owns the create round trips so GraphSettings
 * stays within its layer budget and only reacts to onCreated.
 */
export function GraphCreateStudio({ models, onCreated, onCancel }: {
  models: ModelOption[];
  onCreated: (id: string, openBuilder: boolean) => void;
  onCancel?: () => void;
}) {
  const t = useT();
  const [step, setStep] = useState<"choose" | "configure">("choose");
  const [mode, setMode] = useState<Mode>("blank");
  const [template, setTemplate] = useState<GraphTemplate | null>(null);
  const [expanded, setExpanded] = useState<string | null>(null);
  const [id, setId] = useState("");
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const begin = (next: Mode, picked: GraphTemplate | null = null) => {
    setMode(next);
    setTemplate(picked);
    setId(picked ? picked.graphId : "");
    setName(picked ? t(`settings.graph.template.${picked.id}.name`) : "");
    setError(null);
    setStep("configure");
  };

  const create = async () => {
    const graphId = id.trim();
    const graphName = name.trim();
    if (!graphId || !graphName) return;
    if (mode === "template" && !models[0]) { setError(t("settings.graph.needModel")); return; }
    setBusy(true);
    try {
      const created = await apiFetch<GraphDetail>("/v1/graphs", {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id: graphId, name: graphName }),
      });
      let digest = created.digest;
      if (mode === "template" && template) {
        const ops = graphTemplateSeedOps(template, models[0].ref,
          (taskId) => t(`settings.graph.template.${template.id}.goal.${taskId}`));
        for (const op of ops) {
          const body: Record<string, unknown> = { expectedDigest: digest, task: { id: op.id, value: op.value } };
          if (op.localHero) body.localHero = op.localHero;
          const updated = await apiFetch<GraphDetail>(`/v1/graphs/${encodeURIComponent(graphId)}`, {
            method: "PATCH", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
          });
          digest = updated.digest;
        }
      }
      onCreated(graphId, mode === "ai");
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(false);
    }
  };

  if (step === "configure") {
    return (
      <div className="graph-start-form" role="dialog" aria-label={t("settings.graph.start.title")}>
        {mode === "template" && template && (
          <p className="global-hero-template-origin">{t("settings.graph.start.templateOrigin", { name: t(`settings.graph.template.${template.id}.name`) })}</p>
        )}
        {mode === "ai" && <p className="global-hero-template-origin">{t("settings.graph.start.aiOrigin")}</p>}
        <label>{t("settings.graph.id")}<input autoFocus value={id} placeholder="rna-seq"
          onChange={(event) => { setId(event.target.value); setError(null); }} /></label>
        <label>{t("settings.graph.name")}<input value={name}
          onChange={(event) => { setName(event.target.value); setError(null); }} /></label>
        {error && <span role="alert">{error}</span>}
        <div className="graph-start-actions">
          <button type="button" onClick={() => { setStep("choose"); setError(null); }}>{t("settings.graph.start.back")}</button>
          <button type="button" className="graph-start-create" onClick={() => void create()} disabled={busy || !id.trim() || !name.trim()}>
            {busy ? t("graph.create.creating") : t("graph.create.button")}
          </button>
        </div>
      </div>
    );
  }

  return (
    <div className="hero-start graph-start">
      <header>
        <div>
          <strong>{t("settings.graph.start.title")}</strong>
          <p className="global-hero-hint">{t("settings.graph.start.desc")}</p>
        </div>
        {onCancel && <button type="button" onClick={onCancel}>{t("settings.graph.cancel")}</button>}
      </header>
      <div className="hero-start-rows" role="group" aria-label={t("settings.graph.start.title")}>
        <button type="button" className="hero-start-row" onClick={() => begin("ai")}>
          <Sparkles size={17} />
          <span><strong>{t("settings.graph.start.generate")}</strong><small>{t("settings.graph.start.generateDesc")}</small></span>
          <ChevronRight size={16} />
        </button>
        <button type="button" className="hero-start-row" onClick={() => begin("blank")}>
          <Plus size={17} />
          <span><strong>{t("settings.graph.start.blank")}</strong><small>{t("settings.graph.start.blankDesc")}</small></span>
          <ChevronRight size={16} />
        </button>
        {GRAPH_TEMPLATES.map((item) => {
          const open = expanded === item.id;
          const label = t(`settings.graph.template.${item.id}.name`);
          return (
            <div key={item.id} className="hero-start-template">
              <div className="hero-start-row">
                {/* The row uses the template; the arrow only previews it. */}
                <button type="button" className="hero-start-row-main" onClick={() => begin("template", item)} aria-label={t("settings.graph.start.useTemplate", { name: label })}>
                  <Workflow size={17} />
                  <span><strong>{label}</strong><small>{t(`settings.graph.template.${item.id}.desc`)}</small></span>
                </button>
                <button type="button" className="hero-start-disclosure" aria-expanded={open} aria-label={t("settings.graph.start.toggleDetails", { name: label })} onClick={() => setExpanded(open ? null : item.id)}>
                  <ChevronDown size={16} className={open ? "open" : undefined} />
                </button>
              </div>
              {open && (
                <div className="hero-start-preview">
                  <span className="global-hero-hint">{t("settings.graph.start.previewTasks")}</span>
                  <div className="graph-start-tasks">
                    {Object.entries(item.tasks).map(([taskId, depends]) => (
                      <div key={taskId} className="graph-start-task">
                        <code>{taskId}</code>
                        {depends.length > 0 && <small>{t("settings.graph.start.previewDepends", { deps: depends.join(", ") })}</small>}
                      </div>
                    ))}
                  </div>
                  <span className="global-hero-hint">{t("settings.graph.start.previewBudget", { tokens: DEFAULT_GRAPH_BUDGET })}</span>
                </div>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}