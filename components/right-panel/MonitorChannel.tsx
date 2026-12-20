"use client";

import { useState } from "react";
import { GraphActivityPanel } from "../GraphActivityPanel";
import { RunInspectorPanel } from "../RunInspectorPanel";
import { useT } from "@/components/LocaleProvider";
import { runStatusText } from "@/lib/run-status-copy";
import { useRunMCP } from "@/hooks/useRunMCP";
import { useRunTranscript } from "@/hooks/useRunTranscript";
import { useRunPromptComposition } from "@/hooks/useRunPromptComposition";
import type { PermissionMode } from "@/lib/permission-mode";

/**
 * The Run Monitor channel: the session's run activity and the frozen context of
 * the run being inspected, on one screen. It merges the former Graphs channel
 * (run/node progress) and Status channel (run inspector + summary) so reading a
 * graph node's progress no longer means switching channels to see what it was
 * given.
 *
 * The inspected run defaults to the session's active/newest run (a host or Hero
 * run); opening a graph node inspects that node's child Run instead. The
 * inspector fetches live here so they only run while this channel is on screen,
 * and a null target issues no request.
 */
export function MonitorChannel(props: {
  sessionId: string | null;
  runId: string | null;
  selectedSession: string | null;
  sessionTitle: string;
  activeRun: string | null;
  status: string;
  permissionMode: PermissionMode;
  onCount?: (count: number) => void;
  onOpenArtifact?: (artifact: { sessionId: string; artifactId: string; name: string }) => void;
}) {
  const { sessionId, runId, selectedSession, sessionTitle, activeRun, status, permissionMode, onCount, onOpenArtifact } = props;
  // A node the reader opened wins over the default run, but only for the session
  // it was opened in: a switch falls back to the new session's active run rather
  // than inspecting a child of the previous one. Derived, not an effect, so a
  // session change needs no setState-in-effect.
  const [manual, setManual] = useState<{ session: string | null; runId: string } | null>(null);
  const inspectedRunId = manual && manual.session === sessionId ? manual.runId : runId;

  const prompt = useRunPromptComposition(inspectedRunId);
  const mcp = useRunMCP(inspectedRunId);
  const transcript = useRunTranscript(inspectedRunId);

  return (
    <div className="right-panel-tools monitor-channel">
      <RightPanelSummary
        selectedSession={selectedSession}
        sessionTitle={sessionTitle}
        activeRun={activeRun}
        status={status}
        permissionMode={permissionMode}
      />
      <div className="monitor-graph">
        <GraphActivityPanel
          sessionId={sessionId}
          onCount={onCount}
          onInspectRun={(childRunId) => setManual({ session: sessionId, runId: childRunId })}
          onOpenArtifact={onOpenArtifact}
        />
      </div>
      <div className="monitor-inspector">
        <RunInspectorPanel
          runId={inspectedRunId}
          composition={prompt.composition}
          mcp={mcp.frozen}
          transcript={transcript}
          loading={prompt.loading}
          error={prompt.error}
        />
      </div>
    </div>
  );
}

// The summary reads Worker facts, so the run status must be rendered through
// the copy layer: the wire form is `code` or `code\u001Fdetail`, never UI text.
export function RightPanelSummary({ selectedSession, sessionTitle, activeRun, status, permissionMode }: {
  selectedSession: string | null;
  sessionTitle: string;
  activeRun: string | null;
  status: string;
  permissionMode: PermissionMode;
}) {
  const t = useT();
  return (
    <div className="right-panel-summary">
      {selectedSession ? (
        <>
          <div>{t("status.session", { title: sessionTitle })}</div>
          <div>{t("status.activeRun", { run: activeRun || t("status.none") })}</div>
          <div>{t("status.status", { status: status ? runStatusText(status, t) : t("status.idle") })}</div>
          <div>{t("status.permission", { mode: permissionMode })}</div>
        </>
      ) : (
        <div>{t("status.noSession")}</div>
      )}
    </div>
  );
}