"use client";

import { useCallback, useEffect, useState } from "react";
import { useT } from "@/components/LocaleProvider";
import { apiFetch } from "@/lib/worker-api.client";
import type { components } from "@/lib/worker-api.gen";

type ImmutableFileRevision = components["schemas"]["ImmutableFileRevision"];
type ForkPreview = components["schemas"]["ForkPreview"];

/**
 * Fork a terminal Graph run onto another published revision, preview first.
 *
 * The preview is the point: carrying is gated on frozen execution identity, so
 * switching models re-runs the tasks using that Hero. The reader has to see which
 * tasks re-run BEFORE agreeing, because a fork starts spending as soon as it is
 * created. Nothing here runs until the confirm button is pressed.
 */
export function GraphForkPanel({ sessionId, runId, flowVersionId, handles, onForked }: {
  sessionId: string;
  runId: string;
  flowVersionId: string;
  handles: string[];
  onForked?: (newRunId: string) => void;
}) {
  const t = useT();
  const graphId = flowVersionId.split("@")[0] ?? "";
  const currentRevision = flowVersionId.split("@")[1] ?? "";
  const [revisions, setRevisions] = useState<ImmutableFileRevision[]>([]);
  const [fromTask, setFromTask] = useState(handles[handles.length - 1] ?? "");
  const [toRevision, setToRevision] = useState("");
  const [preview, setPreview] = useState<ForkPreview | null>(null);
  const [busy, setBusy] = useState<"preview" | "fork" | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!graphId) return;
    let cancelled = false;
    void apiFetch<ImmutableFileRevision[]>(`/v1/graphs/${encodeURIComponent(graphId)}/versions`)
      .then((list) => { if (!cancelled) setRevisions(list ?? []); })
      .catch(() => { if (!cancelled) setRevisions([]); });
    return () => { cancelled = true; };
  }, [graphId]);

  // A stale preview must never authorize a fork against a different selection.
  const invalidate = useCallback(() => { setPreview(null); setError(null); }, []);

  const runPreview = useCallback(async () => {
    if (!fromTask) return;
    setBusy("preview");
    setError(null);
    try {
      const query = new URLSearchParams({ fromTask });
      if (toRevision) query.set("toRevision", toRevision);
      const result = await apiFetch<ForkPreview>(
        `/v1/sessions/${encodeURIComponent(sessionId)}/graph-runs/${encodeURIComponent(runId)}/fork-preview?${query}`);
      setPreview(result);
    } catch (reason) {
      setPreview(null);
      setError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  }, [fromTask, toRevision, sessionId, runId]);

  const runFork = useCallback(async () => {
    if (!preview || !fromTask) return;
    setBusy("fork");
    setError(null);
    try {
      const forked = await apiFetch<{ runId: string }>(
        `/v1/sessions/${encodeURIComponent(sessionId)}/graph-runs/${encodeURIComponent(runId)}/fork`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(toRevision ? { fromTask, toRevision } : { fromTask }),
        });
      setPreview(null);
      onForked?.(forked.runId);
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  }, [preview, fromTask, toRevision, sessionId, runId, onForked]);

  if (!graphId || handles.length === 0) return null;

  return (
    <div className="graph-fork" data-testid="graph-fork-panel">
      <span className="graph-fork-title">{t("graph.fork.title")}</span>
      <div className="graph-fork-controls">
        <label>
          {t("graph.fork.fromTask")}
          <select value={fromTask} onChange={(event) => { setFromTask(event.target.value); invalidate(); }}>
            {handles.map((handle) => <option key={handle} value={handle}>{handle}</option>)}
          </select>
        </label>
        <label>
          {t("graph.fork.toRevision")}
          <select value={toRevision} onChange={(event) => { setToRevision(event.target.value); invalidate(); }}>
            <option value="">{t("graph.fork.sameRevision", { revision: currentRevision })}</option>
            {revisions
              .filter((revision) => revisionId(revision.version) !== currentRevision)
              .map((revision) => (
                <option key={revision.version} value={revisionId(revision.version)}>
                  {revisionId(revision.version)}
                </option>
              ))}
          </select>
        </label>
        <button type="button" onClick={() => void runPreview()} disabled={busy !== null || !fromTask}>
          {busy === "preview" ? t("graph.fork.previewing") : t("graph.fork.preview")}
        </button>
      </div>

      {error && <div className="graph-fork-error" role="alert">{error}</div>}

      {preview && (
        <div className="graph-fork-report" data-testid="graph-fork-report">
          <div className="graph-fork-carried">
            <span>{t("graph.fork.carried", { count: String(preview.carried?.length ?? 0) })}</span>
            {(preview.carried ?? []).length > 0 && <span className="graph-fork-handles">{(preview.carried ?? []).join(", ")}</span>}
          </div>
          <ul className="graph-fork-rerun">
            {(preview.rerun ?? []).map((item) => (
              <li key={item.task}>
                <span className="graph-fork-task">{item.task}</span>
                <span className="graph-fork-reason">{item.reason}</span>
              </li>
            ))}
          </ul>
          <p className="graph-fork-note">{t("graph.fork.note")}</p>
          <button type="button" onClick={() => void runFork()} disabled={busy !== null}>
            {busy === "fork" ? t("graph.fork.forking") : t("graph.fork.confirm")}
          </button>
        </div>
      )}
    </div>
  );
}
// revisionId mirrors globalsource.Revision.ID(): the portable ref is v%06d, and
// the picker must send exactly that string, not the bare number.
export function revisionId(version: number): string {
  return `v${String(version).padStart(6, "0")}`;
}
