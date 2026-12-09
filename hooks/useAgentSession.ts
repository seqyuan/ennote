"use client";

import { useCallback, useEffect, useRef, useState } from "react";

import { useT } from "@/components/LocaleProvider";
import type { AgentRun, ApprovalDecision, QuestionAnswer, ToolApprovalRequest } from "@/lib/approval";
import type { RunUsage, SessionContextUsage } from "@/hooks/chat-controller-types";
import type { TurnMessage } from "@/lib/chat-messages";
import { runFailureMessage, errorMessage, isRunNotActive } from "@/lib/provider-errors";
import type { Translator } from "@/lib/messages";
import { registerChildProgress } from "@/hooks/useChildProgress";
import { apiFetch, apiResponse } from "@/lib/worker-api.client";
import type { components } from "@/lib/worker-api.gen";
import { RUN_STATUS_RECONNECTING, decodeRunStatus, encodeRunStatus } from "@/lib/run-status-copy";
import { toolCallIdOf, toolOutputDeltaOf } from "@/lib/tool-identity";
import { useQueuedFollowUps } from "@/hooks/useQueuedFollowUps";

type QueuedInput = components["schemas"]["QueuedInput"];

interface UseAgentSessionInput {
  sessionId: string | null;
  lineageId?: string;
  appendMessage: (message: TurnMessage) => void;
  upsertMessage: (message: TurnMessage) => void;
  refreshLatest: () => Promise<void>;
  refreshSession: () => Promise<unknown>;
  // Phase C: the authoritative run/approval projection from the session store
  // snapshot (fed by the session change feed), replacing /active-run polling.
  activeRun: AgentRun | null;
  pendingApproval: ToolApprovalRequest | null;
  // The queued-input projection of the same snapshot. It is the durable list; the
  // hook only adds the entries it has just created and hides the ones it has just
  // cancelled, so a reload or a second tab shows the same queue.
  queuedInputs: QueuedInput[];
}

function genId(): string {
  if (typeof crypto !== "undefined" && crypto.randomUUID) return crypto.randomUUID();
  return Math.random().toString(36).slice(2) + Date.now().toString(36);
}

export function useAgentSession({ sessionId, lineageId, appendMessage, upsertMessage, refreshLatest, refreshSession,
  activeRun, pendingApproval, queuedInputs }: UseAgentSessionInput) {
  const t = useT();
  const [resolvingApproval, setResolvingApproval] = useState<ApprovalDecision | null>(null);
  const [answeringQuestion, setAnsweringQuestion] = useState(false);
  const [status, setStatus] = useState("");
  const [usage, setUsage] = useState<RunUsage | null>(null);
  const [contextUsage, setContextUsage] = useState<SessionContextUsage | null>(null);
  const [error, setError] = useState<string | null>(null);
  const streamController = useRef<AbortController | null>(null);
  const decisionController = useRef<AbortController | null>(null);
  const generation = useRef(0);
  const decisionGeneration = useRef(0);
  const currentSession = useRef(sessionId);
  const streamConnected = useRef(false);
  const streamedRunId = useRef<string | null>(null);
  // Per-run accumulators and SSE cursors survive the reconnect that re-enters
  // streamAgentEvents; without them a reconnect would restart local text at "".
  const streamStates = useRef<Map<string, AgentStreamState>>(new Map());
  const streamCursors = useRef<Map<string, { value?: string }>>(new Map());
  const [streamNonce, setStreamNonce] = useState(0);
  // The composer dock's queue: authoritative from the snapshot, optimistic for the
  // frame the tab is ahead of it.
  const { rows: pendingFollowUps, queue: queueFollowUp, settle: settleFollowUp, reset: resetFollowUps } =
    useQueuedFollowUps(queuedInputs);

  useEffect(() => { currentSession.current = sessionId; }, [sessionId]);

  // streamRun opens the run-level SSE for a given run and manages the local
  // live-rendering state (status/usage/followUps). The authoritative run and
  // approval projection lives in the session store snapshot now.
  const streamRun = useCallback(async (run: AgentRun, signal: AbortSignal, version: number) => {
    const selected = currentSession.current;
    if (!selected || run.sessionId !== selected) return;
    streamedRunId.current = run.id;
    streamConnected.current = true;
    setStatus(pendingApproval ? encodeRunStatus(pendingApproval.kind === "question" ? "waiting_answer" : "waiting_approval") : run.runKind === "context_compaction" ? encodeRunStatus("compaction_queued") :
      run.status === "waiting_children" ? encodeRunStatus("waiting_children") :
      run.status === "waiting_delegation_admission" ? encodeRunStatus("waiting_delegation_admission") : encodeRunStatus("running"));
    setUsage(null);
    let terminal = false;
    try {
      if (run.runKind === "context_compaction") {
        terminal = await streamCompactionEvents(run.id, setStatus, signal, t);
      } else {
        const streamState = streamStates.current.get(run.id) ?? newAgentStreamState();
        streamStates.current.set(run.id, streamState);
        const cursor = streamCursors.current.get(run.id) ?? { value: undefined as string | undefined };
        streamCursors.current.set(run.id, cursor);
        terminal = await streamAgentEvents(run.id, upsertMessage, setStatus, setUsage, setContextUsage, signal, {
          requested: () => {}, // approval projection is snapshot-authoritative
          resolved: () => {},
          delegated: () => {}, // delegationActive is carried by the snapshot
          followUpConsumed: (id) => {
            if (generation.current !== version) return;
            settleFollowUp(id);
          },
          inputCancelled: (id: string) => {
            if (generation.current !== version) return;
            settleFollowUp(id);
          },
        }, streamState, cursor, t);
      }
    } catch (err) {
      terminal = err instanceof TerminalRunError;
      if (!signal.aborted && generation.current === version) setError((err as Error).message);
    } finally {
      if (generation.current === version) streamConnected.current = false;
      if (!terminal && !signal.aborted && generation.current === version) {
        setStatus(encodeRunStatus(RUN_STATUS_RECONNECTING));
      }
      if (terminal) {
        streamStates.current.delete(run.id);
        streamCursors.current.delete(run.id);
      }
      if (terminal && !signal.aborted && generation.current === version && currentSession.current === selected) {
        resetFollowUps();
        streamController.current = null;
        await refreshSession().catch(() => null);
        await refreshLatest();
        window.setTimeout(() => {
          if (generation.current === version && currentSession.current === selected) setStatus("");
        }, 1600);
      }
    }
  }, [refreshLatest, refreshSession, upsertMessage, pendingApproval, resetFollowUps, settleFollowUp]);

  // watchRun starts streaming a freshly submitted/retried run immediately, so
  // the UI gets fast feedback before the snapshot catches up (≈250ms).
  const watchRun = useCallback((run: AgentRun) => {
    const selected = currentSession.current;
    if (!selected || run.sessionId !== selected) return;
    const version = ++generation.current;
    streamController.current?.abort();
    const controller = new AbortController();
    streamController.current = controller;
    void streamRun(run, controller.signal, version);
  }, [streamRun]);

  // Batched local-state reset, extracted so effects don't call setState inline
  // (react-hooks/set-state-in-effect).
  const resetLiveState = useCallback(() => {
    setResolvingApproval(null);
    setStatus("");
    setUsage(null);
    setContextUsage(null);
    setError(null);
    resetFollowUps();
  }, [resetFollowUps]);

  // Reset on session/branch switch (declared before the streaming effect so it
  // aborts the previous session's run stream first).
  useEffect(() => {
    generation.current += 1;
    streamController.current?.abort();
    decisionController.current?.abort();
    streamedRunId.current = null;
    streamStates.current.clear();
    streamCursors.current.clear();
    // eslint-disable-next-line react-hooks/set-state-in-effect -- deliberate reset on session/branch switch
    resetLiveState();
  }, [lineageId, sessionId, resetLiveState]);

  // Hydrate the context meter when idle (no active run): read the latest
  // Worker-reported projection for the selected session. During a run the live
  // context_usage events own this state, so the fetch only runs between runs.
  useEffect(() => {
    if (!sessionId || activeRun?.id) return;
    let cancelled = false;
    apiFetch<SessionContextUsage | null>(`/v1/sessions/${encodeURIComponent(sessionId)}/context-usage`)
      .then((value) => { if (!cancelled) setContextUsage(value); })
      .catch(() => {});
    return () => { cancelled = true; };
  }, [sessionId, activeRun?.id]);

  // Snapshot-driven streaming: open the run stream when the store snapshot has
  // an active run we are not yet streaming, and tear down when it clears.
  useEffect(() => {
    if (activeRun) {
      if (activeRun.id !== streamedRunId.current) watchRun(activeRun);
    } else if (streamedRunId.current) {
      streamController.current?.abort();
      // A cancelled or interrupted run never yields a terminal frame here, so this
      // is the only place its stream state — which holds the accumulated preview
      // text — would be released.
      streamStates.current.delete(streamedRunId.current);
      streamCursors.current.delete(streamedRunId.current);
      streamedRunId.current = null;
      resetLiveState();
    }
  }, [activeRun, watchRun, resetLiveState]);

  // Reconnect after a run-stream interruption while the run is still active.
  // Depends on the run id (not the whole object) so store snapshot refreshes of
  // the same run do not reset the reconnect timer.
  const activeRunId = activeRun?.id ?? null;
  useEffect(() => {
    if (decodeRunStatus(status).code !== RUN_STATUS_RECONNECTING || !activeRunId) return;
    const timer = window.setTimeout(() => setStreamNonce(current => current + 1), 1000);
    return () => window.clearTimeout(timer);
  }, [status, activeRunId]);

  // Re-stream the current active run on a reconnect nonce bump. Reads the run
  // from a ref so store snapshot refreshes (same id, new object) do not re-fire.
  const activeRunRef = useRef(activeRun);
  useEffect(() => { activeRunRef.current = activeRun; }, [activeRun]);
  useEffect(() => {
    if (streamNonce === 0) return;
    const run = activeRunRef.current;
    if (!run) return;
    streamedRunId.current = null;
    watchRun(run);
  }, [streamNonce, watchRun]);

  const cancel = useCallback(async () => {
    if (!activeRun) return;
    try {
      await apiFetch(`/v1/runs/${encodeURIComponent(activeRun.id)}/cancel`, { method: "POST" });
      streamController.current?.abort();
      generation.current += 1;
      setStatus(encodeRunStatus("cancelled"));
      await refreshSession().catch(() => null);
      await refreshLatest();
    } catch (err) {
      setError((err as Error).message);
    }
  }, [activeRun, refreshLatest, refreshSession]);

  const steer = useCallback(async (text: string) => {
    if (!activeRun || !text.trim()) return false;
    if (pendingApproval?.kind === "question") {
      setError(t("run.status.answerQuestionFirst"));
      return false;
    }
    try {
      setStatus(encodeRunStatus("steering"));
      await apiFetch(`/v1/runs/${encodeURIComponent(activeRun.id)}/inputs`, { method: "POST",
        body: JSON.stringify({ kind: "steer", text, clientRequestId: genId() }) });
      appendMessage({ id: genId(), role: "user", text: `↪ ${text}`, kind: "steer" });
      setStatus(activeRun.status === "waiting_for_approval" ? encodeRunStatus("waiting_approval") : "");
      return true;
    } catch (err) {
      setError(errorMessage(err, t("conversation.error.steer")));
      return false;
    }
  }, [activeRun, appendMessage, pendingApproval, t]);

  const followUp = useCallback(async (text: string): Promise<{ queued: boolean; runEnded: boolean }> => {
    const run = activeRun;
    if (!run || !text.trim()) return { queued: false, runEnded: false };
    if (pendingApproval?.kind === "question") {
      setError(t("run.status.answerQuestionFirst"));
      return { queued: false, runEnded: false };
    }
    try {
      const item = await apiFetch<{ id: string; text: string }>(`/v1/runs/${encodeURIComponent(run.id)}/inputs`, { method: "POST",
        body: JSON.stringify({ kind: "follow_up", text, clientRequestId: genId() }) });
      queueFollowUp({ id: item.id, text: item.text || text });
      return { queued: true, runEnded: false };
    } catch (err) {
      // The run ended between render and submit: the caller can fall back to a
      // normal turn submission instead of dropping the message.
      //
      // The Worker answers a follow-up on a finished Run with 409 run_not_active;
      // isRunNotActive reads the code, not the sentence.
      const runEnded = isRunNotActive(err);
      if (!runEnded) setError(errorMessage(err, t("conversation.error.followUp")));
      return { queued: false, runEnded };
    }
  }, [activeRun, pendingApproval, queueFollowUp, t]);

  const cancelFollowUp = useCallback(async (id: string): Promise<boolean> => {
    const run = activeRun;
    if (!run) return false;
    try {
      await apiFetch(`/v1/runs/${encodeURIComponent(run.id)}/inputs/${encodeURIComponent(id)}`, { method: "DELETE" });
      settleFollowUp(id);
      return true;
    } catch (err) {
      setError(errorMessage(err, t("conversation.error.cancelFollowUp")));
      return false;
    }
  }, [activeRun, settleFollowUp, t]);

  const answerQuestion = useCallback(async (answers: QuestionAnswer[]) => {
    const approval = pendingApproval;
    if (!approval || approval.kind !== "question" || answeringQuestion) return;
    setAnsweringQuestion(true);
    try {
      await apiFetch<ToolApprovalRequest>(`/v1/approval-requests/${encodeURIComponent(approval.id)}/answer`, {
        method: "POST", headers: { "Idempotency-Key": genId() },
        body: JSON.stringify({ answers, clientRequestId: genId() }),
      });
      setStatus(encodeRunStatus("answer_submitted"));
      if (!streamConnected.current && activeRun) {
        streamedRunId.current = null;
        watchRun({ ...activeRun, status: "queued" });
      }
    } catch (err) {
      setError(errorMessage(err, t("conversation.error.answerQuestion")));
    } finally {
      setAnsweringQuestion(false);
    }
  }, [activeRun, answeringQuestion, pendingApproval, watchRun, t]);

  const decideApproval = useCallback(async (decision: ApprovalDecision, standingGrantCallIndexes?: number[]) => {
    const approval = pendingApproval;
    if (!approval || resolvingApproval) return;
    decisionController.current?.abort();
    const controller = new AbortController();
    decisionController.current = controller;
    const version = ++decisionGeneration.current;
    setResolvingApproval(decision);
    try {
      await apiFetch<ToolApprovalRequest>(`/v1/approval-requests/${encodeURIComponent(approval.id)}/decision`, {
        method: "POST", headers: { "Idempotency-Key": genId() },
        body: JSON.stringify({
          decision, clientRequestId: genId(),
          standingGrantCallIndexes: standingGrantCallIndexes ?? [],
        }), signal: controller.signal,
      });
      if (controller.signal.aborted || decisionGeneration.current !== version) return;
      setStatus(encodeRunStatus(decision === "approved" ? "approval_granted" : "approval_rejected"));
      if (!streamConnected.current && activeRun) {
        streamedRunId.current = null;
        watchRun({ ...activeRun, status: "queued" });
      }
    } catch (err) {
      if (!controller.signal.aborted && decisionGeneration.current === version) setError((err as Error).message);
    } finally {
      if (!controller.signal.aborted && decisionGeneration.current === version) setResolvingApproval(null);
    }
  }, [activeRun, pendingApproval, resolvingApproval, watchRun]);

  return {
    activeRun,
    activeRunID: activeRun?.id ?? null,
    contextUsage,
    compacting: activeRun?.runKind === "context_compaction",
    pendingApproval,
    resolvingApproval,
    answeringQuestion,
    answerQuestion,
    status,
    setStatus,
    usage,
    error,
    setError,
    watchRun,
    cancel,
    steer,
    followUp,
    cancelFollowUp,
    pendingFollowUps,
    decideApproval,
  };
}

class TerminalRunError extends Error {}

export interface AgentStreamState {
  assistants: Map<number, { text: string; thinking: string }>;
  toolDeltas: Map<string, { id: string; name: string; argumentsFragment: string }>;
  toolOutputs: Map<string, { text: string; name: string }>;
  usageByIteration: Map<number, RunUsage>;
  /**
   * Calls whose durable result has already arrived. The live stream and the durable
   * stream are ordered independently — the run stream writes durable frames before
   * the live deltas it buffered in the same pass — so a delta for a finished call can
   * arrive afterwards. Rendering it would flip the card back to running and overwrite
   * the result the user just saw.
   */
  finishedTools: Set<string>;
}

export function newAgentStreamState(): AgentStreamState {
  return {
    assistants: new Map(),
    toolDeltas: new Map(),
    toolOutputs: new Map(),
    usageByIteration: new Map(),
    finishedTools: new Set(),
  };
}

async function streamCompactionEvents(runId: string, setStatus: (status: string) => void, signal: AbortSignal, t: Translator): Promise<boolean> {
  const response = await apiResponse(`/v1/runs/${encodeURIComponent(runId)}/events`, { signal });
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  const reader = response.body?.getReader();
  if (!reader) return false;
  const decoder = new TextDecoder();
  let buffer = "";
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true });
      const lines = buffer.split("\n");
      buffer = lines.pop() ?? "";
      for (const rawLine of lines) {
        const line = rawLine.endsWith("\r") ? rawLine.slice(0, -1) : rawLine;
        if (!line.startsWith("data:")) continue;
        const event = JSON.parse(line.slice(5).trimStart());
        switch (event.type) {
          case "context_compaction_started": setStatus(encodeRunStatus("compacting")); break;
          case "context_compaction_retry_scheduled": setStatus(encodeRunStatus("compaction_retry_wait", String(event.payload?.delayMs ?? 0))); break;
          case "context_compaction_retry_started": setStatus(encodeRunStatus("compaction_retry")); break;
          case "context_compaction_completed": setStatus(encodeRunStatus("checkpoint_ready")); break;
          case "context_compaction_failed": throw new TerminalRunError(t("conversation.compaction.failed"));
          case "context_compaction_cancelled": throw new TerminalRunError(t("conversation.compaction.cancelled"));
          case "run_succeeded": return true;
          case "run_failed": throw new TerminalRunError(runFailureMessage(event.payload?.errorCode, t));
          case "run_cancelled": throw new TerminalRunError(t("conversation.compaction.cancelled"));
        }
      }
    }
  } finally { reader.releaseLock(); }
  return false;
}

export async function streamAgentEvents(
  runId: string,
  upsertMessage: (message: TurnMessage) => void,
  setStatus: (status: string) => void,
  setUsage: (usage: RunUsage) => void,
  setContextUsage: (usage: SessionContextUsage) => void,
  signal: AbortSignal,
  approval: {
    requested: () => void;
    resolved: () => void;
    delegated: () => void;
    followUpConsumed: (id: string) => void;
    inputCancelled: (id: string) => void;
  },
  state: AgentStreamState,
  cursor: { value?: string },
  t: Translator,
): Promise<boolean> {
  const headers = new Headers();
  if (cursor.value) headers.set("Last-Event-ID", cursor.value);
  const response = await apiResponse(`/v1/runs/${encodeURIComponent(runId)}/events`, { signal, headers });
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  const reader = response.body?.getReader();
  if (!reader) return false;
  const decoder = new TextDecoder();
  let buffer = "";
  const { assistants, toolDeltas, toolOutputs } = state;
  // Accumulate live tool stdout/stderr per (toolCallId, stream) so deltas append
  // instead of overwriting via the upsert merge.
  // Track live frames: live deltas (text_delta etc.) arrive with event: live.
  // Durable frames carry the same event types for legacy compatibility, but
  // since the worker now dual-writes, we must consume ONLY the live frames for
  // rendering deltas to avoid duplicate text. Durable delta types are ignored.
  let currentEventName: string | null = null;
  let liveFrame = false;
  // Accumulated per-step usage across the run. usage_updated fires per model
  // call, so a step that retries (or Anthropic, which reports usage twice per
  // attempt via message_start + message_delta) would otherwise double count.
  // Last-wins per iteration keeps the newest full snapshot for each step.
  const { usageByIteration } = state;

  function recordUsage(iteration: number, usage: Partial<RunUsage>): void {
    usageByIteration.set(iteration, {
      uncachedInputTokens: Number(usage.uncachedInputTokens ?? 0),
      cacheReadTokens: Number(usage.cacheReadTokens ?? 0),
      cacheWriteTokens: Number(usage.cacheWriteTokens ?? 0),
      outputTokens: Number(usage.outputTokens ?? 0),
      reasoningTokens: Number(usage.reasoningTokens ?? 0),
    });
    const total: RunUsage = { uncachedInputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0, outputTokens: 0, reasoningTokens: 0 };
    for (const value of usageByIteration.values()) {
      total.uncachedInputTokens += value.uncachedInputTokens;
      total.cacheReadTokens += value.cacheReadTokens;
      total.cacheWriteTokens += value.cacheWriteTokens;
      total.outputTokens += value.outputTokens;
      total.reasoningTokens += value.reasoningTokens;
    }
    setUsage(total);
  }

  function assistant(iteration: number) {
    const value = assistants.get(iteration) ?? { text: "", thinking: "" };
    assistants.set(iteration, value);
    return value;
  }
  function flushAssistant(iteration: number) {
    const value = assistant(iteration);
    upsertMessage({ id: `${runId}-assistant-${iteration}`, role: "assistant", text: value.text, thinking: value.thinking });
  }
  function upsertTool(payload: Record<string, unknown>, state: TurnMessage["toolState"]) {
    const callID = toolCallIdOf(payload);
    const args = payload.arguments && typeof payload.arguments === "object" && !Array.isArray(payload.arguments)
      ? payload.arguments as Record<string, unknown> : undefined;
    upsertMessage({
      id: `${runId}-tool-${callID}`,
      role: "tool",
      kind: "tool",
      toolCallId: callID,
      toolName: String(payload.toolName ?? payload.name ?? "tool"),
      text: String(payload.content ?? payload.reason ?? ""),
      arguments: args,
      argumentsFragment: typeof payload.argumentsFragment === "string" ? payload.argumentsFragment : undefined,
      isError: Boolean(payload.isError) || state === "failed",
      toolState: state,
      runId,
    });
  }

  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true });
      const lines = buffer.split("\n");
      buffer = lines.pop() ?? "";
      for (const rawLine of lines) {
        const line = rawLine.endsWith("\r") ? rawLine.slice(0, -1) : rawLine;
        if (line.startsWith("id:")) {
          const id = line.slice(3).trim();
          if (id) cursor.value = id;
          continue;
        }
        if (line.startsWith("event:")) {
          currentEventName = line.slice(6).trim();
          liveFrame = currentEventName === "live";
          continue;
        }
        if (line.startsWith(":")) continue; // comment / heartbeat
        if (!line.startsWith("data:")) continue;
        const event = JSON.parse(line.slice(5).trimStart());
        // liveFrame must be reset after the data line; only deltas use event: live.
        const wasLive = liveFrame;
        liveFrame = false;
        const payload = (event.payload ?? {}) as Record<string, unknown>;
        const iteration = typeof payload.iteration === "number" ? payload.iteration : 1;
        switch (event.type) {
          case "usage_updated": {
            const usage = payload.usage as Partial<RunUsage> | undefined;
            if (usage) recordUsage(iteration, usage);
            break;
          }
          case "context_usage": {
            const usage = payload as SessionContextUsage | undefined;
            if (usage && typeof usage.contextWindow === "number") setContextUsage(usage);
            break;
          }
          case "text_delta": case "thinking_delta": {
            // Consume only live-frame deltas to avoid duplicates.
            if (!wasLive) break;
            if (event.type === "text_delta") assistant(iteration).text += String(payload.text ?? "");
            else assistant(iteration).thinking += String(payload.text ?? "");
            flushAssistant(iteration);
            break;
          }
          case "model_call_retry_scheduled":
            assistants.set(iteration, { text: "", thinking: "" }); flushAssistant(iteration);
            setStatus(encodeRunStatus("model_retry", String(payload.delayMs ?? 0))); break;
          case "context_pruned": setStatus(encodeRunStatus("preparing_context")); break;
          case "context_compaction_planned": setStatus(encodeRunStatus("compaction_queued")); break;
          case "context_compaction_started": setStatus(encodeRunStatus("compacting")); break;
          case "context_compaction_retry_scheduled": setStatus(encodeRunStatus("compaction_retry_wait", String(payload.delayMs ?? 0))); break;
          case "context_compaction_completed": setStatus(encodeRunStatus("checkpoint_ready")); break;
          case "run_context_compaction_planned": setStatus(encodeRunStatus("preparing_run_context")); break;
          case "run_context_compaction_started": setStatus(encodeRunStatus("compacting_run")); break;
          case "run_context_compaction_retry_scheduled": setStatus(encodeRunStatus("run_compaction_retry", String(payload.delayMs ?? 0))); break;
          case "run_context_compaction_completed": setStatus(encodeRunStatus("run_context_compacted")); break;
          case "run_context_compaction_failed": setStatus(encodeRunStatus("run_compaction_skipped")); break;
          case "run_context_compaction_cancelled": setStatus(""); break;
          case "context_checkpoint_selected": setStatus(encodeRunStatus("using_checkpoint")); break;
          case "output_truncated": setStatus(encodeRunStatus(Number(payload.partialToolCallCount ?? 0) > 0 ? "recovering_tool" : "output_truncated")); break;
          case "tool_call_delta": {
            if (!wasLive) break; // legacy durable deltas ignored
            // Streaming arguments for a call that already finished: same reason as
            // for output, and it would downgrade the card to "pending".
            const streamingID = payload.id ? String(payload.id) : "";
            if (streamingID && state.finishedTools.has(streamingID)) break;
            const key = `${iteration}:${payload.index ?? 0}`;
            const partial = toolDeltas.get(key) ?? { id: "", name: "tool", argumentsFragment: "" };
            if (payload.id) partial.id = String(payload.id);
            if (payload.name) partial.name = String(payload.name);
            partial.argumentsFragment += String(payload.argumentsFragment ?? "");
            toolDeltas.set(key, partial);
            upsertTool({ ...payload, toolCallId: partial.id || key, toolName: partial.name,
              argumentsFragment: partial.argumentsFragment }, "pending");
            break;
          }
          case "child_progress": {
            // Live-only per-task activity for delegated children (published on
            // the parent run's live channel). Non-durable; the nested activity
            // panel merges it with polled delegation state.
            if (!wasLive) break;
            registerChildProgress({
              delegationGroupId: String(payload.delegationGroupId ?? ""),
              taskName: String(payload.taskName ?? ""),
              childRunId: String(payload.childRunId ?? ""),
              activity: String(payload.activity ?? ""),
              tokens: Number(payload.tokens ?? 0),
            });
            break;
          }
          case "tool_output_delta": {
            // Live tool stdout/stderr streaming: accumulate per call so text appends.
            if (!wasLive) break;
            // The contract's shape, enforced here: a producer that renames a field or
            // drops the identity must not draw output on the wrong card.
            const delta = toolOutputDeltaOf(payload);
            if (!delta) break;
            const callID = delta.toolCallId;
            // The durable result is authoritative and already on screen. A delta
            // that overtakes it is stale output, not newer output.
            if (state.finishedTools.has(callID)) break;
            const stream = delta.stream;
            const text = delta.text;
            // The name is only known when a payload carries one. Leaving it empty
            // and omitting the property keeps whatever tool_call_started set, where
            // sending a placeholder would overwrite it — upsertMessage merges.
            const entry = toolOutputs.get(callID) ?? { text: "", name: "" };
            if (delta.toolName) entry.name = delta.toolName;
            if (stream === "stderr") entry.text += `[stderr] ${text}`;
            else entry.text += text;
            toolOutputs.set(callID, entry);
            upsertMessage({
              id: `${runId}-tool-${callID}`,
              role: "tool",
              kind: "tool",
              toolCallId: callID,
              ...(entry.name ? { toolName: entry.name } : {}),
              text: entry.text,
              isError: false,
              toolState: "running",
              runId,
            });
            break;
          }
          case "tool_call_started": {
            // A started event re-opens the call: an id can be reused after a failure,
            // and the second attempt's preview starts empty.
            const startedID = toolCallIdOf(payload);
            state.finishedTools.delete(startedID);
            state.toolOutputs.delete(startedID);
            setStatus(encodeRunStatus("running_tool", String(payload.toolName ?? "tool"))); upsertTool(payload, "running");
            break;
          }
          case "tool_call_completed": {
            setStatus("");
            if (payload.toolName === "delegate_tasks" || payload.toolName === "delegate_heroes") approval.delegated();
            const callID = toolCallIdOf(payload);
            toolOutputs.delete(callID); // final result replaces the live preview
            state.finishedTools.add(callID);
            upsertTool(payload, payload.isError ? "failed" : "completed");
            break;
          }
          case "tool_call_failed": {
            const callID = toolCallIdOf(payload);
            toolOutputs.delete(callID);
            state.finishedTools.add(callID);
            upsertTool(payload, "failed");
            break;
          }
          case "tool_policy_denied":
          case "tool_policy_terminated":
          case "tool_call_skipped":
            // Terminal for the call like a completion: a later delta would flip the
            // card back to running.
            state.finishedTools.add(toolCallIdOf(payload));
            upsertTool(payload, String(payload.reason ?? "").includes("approval_rejected") ? "rejected" : "failed"); break;
          case "model_route_selected": setStatus(encodeRunStatus("using_model", String(payload.apiModel ?? "selected model"))); break;
          case "vision_fallback_started": setStatus(encodeRunStatus("describing_image")); break;
          case "vision_fallback_completed": setStatus(encodeRunStatus("image_ready")); break;
          case "approval_requested": setStatus(encodeRunStatus("waiting_approval")); approval.requested(); break;
          case "approval_resolved": setStatus(encodeRunStatus("resuming")); approval.resolved(); break;
          case "follow_up_consumed": {
            // queueItemId is what the Worker actually drained. A client that keeps
            // an optimistic queue cannot infer it from position when another tab
            // queued an older input; without it, let the snapshot drop the row.
            const queueItemId = String(payload.queueItemId ?? "");
            if (queueItemId) approval.followUpConsumed(queueItemId);
            break;
          }
          case "input_cancelled": {
            const queueItemId = String(payload.queueItemId ?? "");
            if (queueItemId) approval.inputCancelled(queueItemId);
            break;
          }
          case "run_succeeded": setStatus(encodeRunStatus("completed")); return true;
          case "run_cancelled": setStatus(encodeRunStatus("cancelled")); return true;
          case "run_interrupted": setStatus(encodeRunStatus("interrupted")); return true;
          case "run_failed": throw new TerminalRunError(runFailureMessage(payload.errorCode as string | undefined, t));
        }
      }
    }
  } finally { reader.releaseLock(); }
  return false;
}
