"use client";

import { AlertTriangle, Bot, Check, Loader2, Pencil, Send } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useT } from "@/components/LocaleProvider";
import { mergeProposalEdit } from "@/lib/graph-ops";
import { apiFetch } from "@/lib/worker-api.client";
import type { FlowTask, GraphDetail, ModelOption } from "./types";

interface BuilderMessage { id: string; role: "user" | "assistant"; content: string; ordinal: number }
interface BuilderOperation { kind: string; taskId?: string; depends?: string[]; task?: FlowTask; name?: string; description?: string }
interface PublishDiagnostic { code: string; message: string; field?: string }
interface BuilderProposal {
  id: string;
  summary: string;
  operations: BuilderOperation[];
  /** Apply blockers. These alone disable the button. */
  diagnostics: string[];
  /** The publish verdict. Reported, never blocking: a draft may be unpublishable. */
  publishDiagnostics?: PublishDiagnostic[];
  /** Set when the publish check did not run, so an empty list is not "no problems". */
  publishDiagnosticsUnavailable?: string;
  status: string;
}
interface BuilderThread { graphId: string; modelProfileId?: string; messages: BuilderMessage[]; proposal?: BuilderProposal }

/** The goal/depends draft of one editable proposal Task, depends as typed text. */
type OpEdit = { goal: string; depends: string };

export function GraphBuilderPanel({ graphId, models, onApplied, setError }: {
  graphId: string;
  models: ModelOption[];
  onApplied: (graphId: string) => void;
  setError: (message: string | null) => void;
}) {
  const [thread, setThread] = useState<BuilderThread | null>(null);
  const [modelId, setModelId] = useState("");
  const [instruction, setInstruction] = useState("");
  const [busy, setBusy] = useState<"loading" | "sending" | "applying" | null>(null);
  const [editing, setEditing] = useState(false);
  const [edits, setEdits] = useState<Record<string, OpEdit>>({});
  const t = useT();

  const load = useCallback(async () => {
    setBusy("loading");
    try {
      const next = await apiFetch<BuilderThread>(`/v1/graphs/${encodeURIComponent(graphId)}/builder`);
      setThread(next);
      setModelId(next.modelProfileId || models[0]?.model.id || "");
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  }, [graphId, models, setError]);

  useEffect(() => {
    const timer = window.setTimeout(() => void load(), 0);
    return () => window.clearTimeout(timer);
  }, [load]);

  const send = async () => {
    if (!instruction.trim() || !modelId || busy) return;
    setBusy("sending");
    try {
      const next = await apiFetch<BuilderThread>(`/v1/graphs/${encodeURIComponent(graphId)}/builder/messages`, {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ modelProfileId: modelId, instruction: instruction.trim() }),
      });
      setThread(next);
      setInstruction("");
      setEditing(false);
      setEdits({});
      setError(null);
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  };

  // The edit draft of one proposal Task: the reader's tweak, or the proposed value.
  const editDraft = (op: BuilderOperation): OpEdit =>
    edits[op.taskId ?? ""] ?? { goal: op.task?.goal ?? "", depends: (op.task?.depends ?? []).join(", ") };
  const setOpEdit = (op: BuilderOperation, patch: Partial<OpEdit>) => {
    const id = op.taskId ?? "";
    setEdits((current) => ({ ...current, [id]: { ...(current[id] ?? editDraft(op)), ...patch } }));
  };

  const apply = async () => {
    const proposal = thread?.proposal;
    if (!proposal || proposal.diagnostics.length > 0 || busy) return;
    setBusy("applying");
    try {
      const updated = await apiFetch<GraphDetail>(`/v1/graphs/${encodeURIComponent(graphId)}/builder/proposals/${encodeURIComponent(proposal.id)}/apply`, { method: "POST" });
      // Apply returns the post-Apply definition: the FULL merged Task is the safe
      // base for a goal/depends tweak, so an edit never drops a field merge kept.
      const tasks = updated.definition?.tasks ?? {};
      let digest = updated.digest;
      for (const op of proposal.operations) {
        const id = op.taskId;
        const edit = id ? edits[id] : undefined;
        if (op.kind !== "upsert_task" || !id || !edit || !tasks[id]) continue;
        const value = mergeProposalEdit(tasks[id], {
          goal: edit.goal,
          depends: edit.depends.split(",").map((entry) => entry.trim()).filter(Boolean),
        });
        const saved = await apiFetch<GraphDetail>(`/v1/graphs/${encodeURIComponent(graphId)}`, {
          method: "PATCH", headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ expectedDigest: digest, task: { id, value } }),
        });
        digest = saved.digest;
      }
      setEditing(false);
      setEdits({});
      onApplied(graphId);
      await load();
      setError(null);
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  };

  const proposal = thread?.proposal;
  return (
    <aside className="graph-builder-pane">
      <div className="graph-section-heading"><div><span>{t("graph.builder.title")}</span><p>{t("graph.builder.desc")}</p></div><Bot size={18} /></div>
      <div className="graph-builder-content">
        <label className="graph-builder-model">{t("graph.builder.model")}
          <select value={modelId} onChange={(event) => setModelId(event.target.value)} disabled={Boolean(busy)}>
            {models.map((option) => <option key={option.model.id} value={option.model.id}>{option.label}</option>)}
          </select>
        </label>
        <div className="graph-builder-messages" aria-live="polite">
          {busy === "loading" && <div className="graph-builder-loading"><Loader2 className="spin" size={16} /> {t("graph.builder.loading")}</div>}
          {thread?.messages.map((message) => <div key={message.id} className={`graph-builder-message is-${message.role}`}><span>{message.role === "user" ? t("graph.builder.you") : t("graph.builder.assistant")}</span><p>{message.content}</p></div>)}
          {!busy && (thread?.messages.length ?? 0) === 0 && <div className="graph-builder-intro"><Bot size={22} /><p>{t("graph.builder.hint")}</p></div>}
        </div>
        {proposal && <div className={`graph-builder-proposal ${proposal.diagnostics.length ? "is-invalid" : ""}`}>
          <header>{proposal.diagnostics.length ? <AlertTriangle size={15} /> : <Check size={15} />}<strong>{t("graph.builder.proposal")}</strong><span>{t("graph.builder.changes", { count: proposal.operations.length })}</span></header>
          <p>{proposal.summary}</p>
          <ul>{proposal.operations.map((operation, index) => (
            <li key={index} className="graph-builder-op">
              <div className="graph-builder-op-head"><code>{operation.kind}</code>{operation.taskId ? <span> · {operation.taskId}</span> : null}</div>
              {operation.kind === "upsert_task" && operation.task && (editing ? (
                <div className="graph-builder-op-edit">
                  <label>{t("graph.task.goal")}<textarea rows={2} value={editDraft(operation).goal} onChange={(event) => setOpEdit(operation, { goal: event.target.value })} /></label>
                  <label>{t("graph.builder.depends")}<input value={editDraft(operation).depends} onChange={(event) => setOpEdit(operation, { depends: event.target.value })} /></label>
                </div>
              ) : (
                <div className="graph-builder-op-body">
                  {operation.task.hero && <code>{operation.task.hero}</code>}
                  {operation.task.goal && <p>{operation.task.goal}</p>}
                  {(operation.task.depends ?? []).length > 0 && <small>{t("graph.builder.dependsOn", { deps: (operation.task.depends ?? []).join(", ") })}</small>}
                </div>
              ))}
              {operation.kind === "set_dependencies" && <small>{t("graph.builder.dependsOn", { deps: (operation.depends ?? []).join(", ") })}</small>}
              {operation.kind === "update_graph" && <small>{[operation.name, operation.description].filter(Boolean).join(" · ")}</small>}
            </li>
          ))}</ul>
          {proposal.diagnostics.map((diagnostic) => <div className="graph-builder-diagnostic" key={diagnostic}>{diagnostic}</div>)}
          {/* The publish verdict is a report, not a gate: Apply stays enabled. */}
          {(proposal.publishDiagnostics?.length ?? 0) > 0 && <div className="graph-builder-diagnostic" role="status">
            <strong>{t("graph.builder.publishBlocked")}</strong>
            <div>{proposal.publishDiagnostics?.map((diagnostic) => <div key={`${diagnostic.field ?? ""}.${diagnostic.code}.${diagnostic.message}`}>
              {t("graph.builder.publishDiagnostic", { code: diagnostic.code, message: diagnostic.message })}
            </div>)}</div>
          </div>}
          {!proposal.publishDiagnostics?.length && proposal.publishDiagnosticsUnavailable &&
            <div className="graph-builder-diagnostic" role="status" title={proposal.publishDiagnosticsUnavailable}>
              {t("graph.builder.publishUnavailable")}
            </div>}
          <div className="graph-builder-proposal-actions">
            {proposal.operations.some((operation) => operation.kind === "upsert_task" && operation.task) && (
              <button type="button" className="graph-builder-edit-toggle" onClick={() => setEditing((value) => !value)} disabled={Boolean(busy)}>
                <Pencil size={14} /> {editing ? t("graph.builder.doneEditing") : t("graph.builder.edit")}
              </button>
            )}
            <button type="button" onClick={() => void apply()} disabled={proposal.diagnostics.length > 0 || Boolean(busy)}>{busy === "applying" ? t("graph.builder.applying") : t("graph.builder.apply")}</button>
          </div>
          {editing && <p className="graph-builder-edit-hint">{t("graph.builder.editHint")}</p>}
        </div>}
        <div className="graph-builder-composer">
          <textarea value={instruction} onChange={(event) => setInstruction(event.target.value)} aria-label={t("graph.builder.inputAria")} placeholder={t("graph.builder.placeholder")} disabled={Boolean(busy) || !modelId} onKeyDown={(event) => { if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) void send(); }} />
          <button type="button" onClick={() => void send()} disabled={!instruction.trim() || !modelId || Boolean(busy)} aria-label={t("graph.builder.sendAria")}>{busy === "sending" ? <Loader2 className="spin" size={17} /> : <Send size={17} />}</button>
        </div>
      </div>
    </aside>
  );
}