"use client";

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useT } from "@/components/LocaleProvider";
import type { TextAttachment } from "@/components/Composer";
import type { RunAgentFlow, Session } from "@/components/settings/types";
import type { AgentRun } from "@/lib/approval";
import type { TurnMessage } from "@/lib/chat-messages";
import {
  frozenPermissionMode,
  permissionPolicyID,
  withRunConfig,
  type PermissionMode,
  type ThinkingEffort,
} from "@/lib/permission-mode";
import { DEFAULT_PERMISSION_EVENT, readDefaultPermissionMode } from "@/lib/default-permission";
import { errorMessage } from "@/lib/provider-errors";
import { encodeRunStatus } from "@/lib/run-status-copy";
import { apiFetch } from "@/lib/worker-api.client";
import type { components } from "@/lib/worker-api.gen";
import type { usePromptTemplates } from "@/hooks/usePromptTemplates";
import type { useSettingsProfiles } from "@/hooks/useSettingsProfiles";
import { useHeroSelection } from "./useHeroSelection";
import { useAttachments } from "./useAttachments";
import { useComposerSkills } from "./useComposerSkills";
import { usePromptExpansion } from "./usePromptExpansion";
import type { ChatActions, ComposerView } from "./chat-controller-types";

type TurnSubmission = components["schemas"]["TurnSubmission"];
type CompactionSubmission = components["schemas"]["CompactionSubmission"];

function genId(): string {
  if (typeof crypto !== "undefined" && crypto.randomUUID) return crypto.randomUUID();
  return Math.random().toString(36).slice(2) + Date.now().toString(36);
}

function appendTextAttachments(text: string, attachments: TextAttachment[]): string {
  if (attachments.length === 0) return text;
  const sections = attachments.map((attachment) => [
    `--- Attached file: ${attachment.name} ---`,
    attachment.text,
    `--- End attached file: ${attachment.name} ---`,
  ].join("\n"));
  return [text.trim(), ...sections].filter(Boolean).join("\n\n");
}

/**
 * The slice of the session-data hooks the composer needs. Supplied by
 * useChatController so the composer stays a pure state+action unit.
 */
export type ChatRuntime = {
  activeRunID: string | null;
  activeRunRecord: AgentRun | null;
  questionPending: boolean;
  setStatus: (status: string) => void;
  setError: (error: string | null) => void;
  watchRun: (run: AgentRun) => void;
  steer: (text: string) => Promise<boolean>;
  followUp: (text: string) => Promise<{ queued: boolean; runEnded: boolean }>;
  appendTransient: (message: TurnMessage) => void;
  removeTransient: (id: string) => void;
  refreshSelectedSession: () => Promise<Session | null>;
};

export type ChatComposerDeps = {
  selectedSession: string | null;
  selectedProject: string | null;
  sessionRecord: Session | null | undefined;
  promptCatalog: ReturnType<typeof usePromptTemplates>;
  settings: ReturnType<typeof useSettingsProfiles>;
  runtime: ChatRuntime;
};

export function useChatComposer(deps: ChatComposerDeps): { composer: ComposerView; actions: ChatActions } {
  const { selectedSession, selectedProject, sessionRecord, promptCatalog, settings, runtime } = deps;
  const agent = runtime;
  const t = useT();

  // Composer state (owned here; reset declaratively on session switch).
  const [input, setInput] = useState("");
  const {
    pendingImage, textAttachments,
    uploadImage, attachFiles, removeTextAttachment,
    clearPendingImage, clearAttachments, restoreAttachments,
  } = useAttachments({ selectedProject, selectedSession, runtime: agent });
  const [modelOverrides, setModelOverrides] = useState<Record<string, string>>({});
  const [permissionMode, setPermissionMode] = useState<PermissionMode>("discuss");

  // Adopt the persisted new-session permission default once mounted (client-only,
  // so the SSR paint stays deterministic and hydration-safe), and follow live
  // changes made from the settings General tab.
  useEffect(() => {
    // eslint-disable-next-line react-hooks/set-state-in-effect
    setPermissionMode(readDefaultPermissionMode());
    const onDefaultChange = (event: Event) => {
      const mode = (event as CustomEvent<PermissionMode>).detail;
      if (mode === "discuss" || mode === "ask" || mode === "auto") setPermissionMode(mode);
    };
    window.addEventListener(DEFAULT_PERMISSION_EVENT, onDefaultChange);
    return () => window.removeEventListener(DEFAULT_PERMISSION_EVENT, onDefaultChange);
  }, []);
  const [effortOverrides, setEffortOverrides] = useState<Record<string, ThinkingEffort>>({});
  const [compactionPrompt, setCompactionPrompt] = useState<{ open: boolean; instructions: string; busy: boolean }>({
    open: false, instructions: "", busy: false,
  });
  const { heroes, selectedHeroId, setSelectedHeroId } = useHeroSelection(selectedProject);
  const skillCatalog = useComposerSkills(selectedProject);
  const [pendingSkills, setPendingSkills] = useState<string[]>([]);
  const [pendingGraph, setPendingGraph] = useState<{ name: string; version?: number } | null>(null);
  const selectedSessionRef = useRef<string | null>(selectedSession);

  // Command expansion + panel (usePromptExpansion). Local aliases preserve every
  // existing reference below.
  const {
    setInputVersioned, expandDraftOrFallback, expandedVersion, draftVersion,
    flowCatalog, commandPanelOpen, promptPanelDismissed, setPromptPanelDismissed,
    expanding, expandDiag, setExpandDiag,
  } = usePromptExpansion({
    selectedProject, selectedSession, input, promptCatalog, heroes, setInput, setError: agent.setError,
  });

  useEffect(() => {
    selectedSessionRef.current = selectedSession;
  }, [selectedSession]);

  // Declarative composer reset on session switch (paint-before, no flash of a
  // previous session's draft). Post-send clearing stays explicit in sendTurn.
  // The reset intentionally mirrors what selectSession used to do synchronously;
  // moving it here is the point of the design (§4.1.2), so the cascading-state
  // rule is bypassed for this deliberate effect.
  const previousSession = useRef(selectedSession);
  useLayoutEffect(() => {
    const previous = previousSession.current;
    previousSession.current = selectedSession;
    // Keep the draft when a project lands on its first blank session (dsh
    // connectWorkspace). Switching between real sessions still clears.
    if (previous === null && selectedSession) return;
    setInputVersioned("");
    setPendingSkills([]);
    setPendingGraph(null);
    clearAttachments();
  }, [selectedSession, setInputVersioned, clearAttachments]);

  // Derived composer inputs.
  const selectedModelId = selectedSession
    ? modelOverrides[selectedSession]
      ?? sessionRecord?.defaultModelProfileId
      ?? settings.models.find((model) => model.isDefault)?.id
      ?? settings.models[0]?.id
      ?? null
    : null;

  // Effort is per-session like dsh's durable ModelSelection.reasoningEffort.
  // The Worker session record has no effort field; the next turn still sends
  // it on the run config. `"default"` is the catalog defaultEffort.
  const thinkingEffort: ThinkingEffort = selectedSession
    ? (effortOverrides[selectedSession] ?? "default")
    : "default";
  const setThinkingEffort = useCallback((effort: ThinkingEffort) => {
    if (!selectedSession) return;
    setEffortOverrides((current) => ({ ...current, [selectedSession]: effort }));
  }, [selectedSession]);

  const selectedPermissionPolicyID = useCallback(
    () => { return permissionPolicyID(settings.policies, permissionMode); },
    [permissionMode, settings.policies],
  );
  // The frozen Run is authoritative: a Hero Run pins the mode through the
  // Hero's permissionCeiling, a host Run through the frozen tool policy. The
  // local selection only shows before a Run exists (or if the snapshot is
  // missing).
  const displayedPermissionMode = useCallback(
    () => frozenPermissionMode(agent.activeRunRecord, settings.policies) ?? permissionMode,
    [agent.activeRunRecord, permissionMode, settings.policies],
  );

  // ——— Chat actions ———

  const sendTurn = useCallback(async (text: string, toolPolicyProfileId: string) => {
    if (!selectedSession) return;
    const sessionAtSend = selectedSession;
    const image = pendingImage;
    const attachments = textAttachments;
    const contextualText = appendTextAttachments(text, attachments);
    const attachmentSummary = attachments.length ? `[Files: ${attachments.map((item) => item.name).join(", ")}]` : "";
    const optimisticId = genId();
    setInputVersioned("");
    clearAttachments();
    agent.setStatus(encodeRunStatus("sending"));
    agent.appendTransient({ id: optimisticId, role: "user", text: [text, image ? `[Image: ${image.name}]` : "", attachmentSummary].filter(Boolean).join("\n") });
    try {
      const payload = image ? {
        content: [...(contextualText ? [{ type: "text", text: contextualText }] : []), { type: "image", artifactId: image.id }],
      } : { text: contextualText };
      const selectedHero = heroes.find((role) => role.id === selectedHeroId) ?? null;
      const endpoint = `/v1/sessions/${encodeURIComponent(sessionAtSend)}/invocations`;
      const skills = pendingSkills.map((id) => ({ id }));
      const withSkills = skills.length > 0 ? { ...payload, skills } : payload;
      const body = selectedHero && selectedHero.currentVersionId
        ? { ...withSkills, target: { kind: "hero", objectId: selectedHero.id,
            versionId: selectedHero.currentVersionId, contextMode: "room" } }
        : { ...withRunConfig(withSkills, toolPolicyProfileId, selectedModelId, thinkingEffort), target: { kind: "host" } };
      const turn = await apiFetch<TurnSubmission>(endpoint, {
        method: "POST", headers: { "Idempotency-Key": genId() }, body: JSON.stringify(body),
      });
      if (selectedSessionRef.current !== sessionAtSend) return;
      // One-shot: a Skill chosen for this turn must not silently apply to the
      // next one. The Hero stays, because it answers "who am I talking to".
      setPendingSkills([]);
      agent.setError(null);
      void agent.watchRun(turn.run as AgentRun);
    } catch (reason) {
      if (selectedSessionRef.current === sessionAtSend) {
        // A rejected submit leaves no residue: the draft and its attachments go
        // back to the composer, the optimistic bubble is withdrawn (the Worker
        // never accepted it), and the "sending" status is released.
        setInputVersioned(text);
        restoreAttachments(image, attachments);
        agent.removeTransient(optimisticId);
        agent.setStatus("");
        agent.setError(errorMessage(reason, t("composer.error.send")));
      }
    }
  }, [selectedSession, pendingImage, textAttachments, agent, selectedModelId,
    selectedHeroId, heroes, pendingSkills, setInputVersioned, thinkingEffort, clearAttachments, restoreAttachments, t]);

  // A Skill or graph pill is meaningless while a run is active: steer and follow-up
  // carry text only, so the picker must not offer them.
  const oneShotLocked = Boolean(agent.activeRunID);

  // Graph invocation is global; the Worker derives Project and workspace from
  // the selected Session when it creates the Run.
  const invokeGraph = useCallback(async (name: string, version?: number, rawParams?: string) => {
    if (!selectedSession) {
      agent.setError(t("composer.error.selectSessionForGraph"));
      return false;
    }
    const inputs: Record<string, string> = {};
    if (rawParams) {
      for (const pair of rawParams.split(/\s+/)) {
        const [key, ...rest] = pair.split("=");
        if (key && rest.length > 0) inputs[key] = rest.join("=");
      }
    }
    try {
      await apiFetch<RunAgentFlow>(`/v1/graphs/${encodeURIComponent(name)}/runs`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          sessionId: selectedSession, name, version: version ?? 0, inputs,
        }),
      });
      setInputVersioned("");
      agent.setError(null);
      return true;
    } catch (reason) {
      agent.setError(reason instanceof Error ? reason.message : t("composer.error.invokeGraph"));
      return false;
    }
  }, [selectedSession, agent, setInputVersioned, t]);

  const policyId = selectedPermissionPolicyID();

  const submit = useCallback(async () => {
    // A picked graph is content on its own: a graph whose inputs are optional
    // must be invocable from an empty draft.
    if (!selectedSession || (!input.trim() && !pendingImage && textAttachments.length === 0 && !pendingGraph) || agent.activeRunID) return;

    // Graph addressing gates run BEFORE the normal turn: an explicit
    // /invoke_agent_flow command or a leading @graph:name[@version] token is a
    // Host orchestration call, never a chat message.
    const invokeMatch = input.trim().match(/^\/invoke_agent_flow\s+(\S+)(?:\s+([\s\S]+))?$/);
    if (invokeMatch) {
      const [name, version] = invokeMatch[1].split("@");
      void invokeGraph(name, version ? Number(version) : undefined, invokeMatch[2]);
      return;
    }
    if (pendingGraph) {
      // The draft carries `key=value` pairs for the flow. Prose is not a parameter
      // list, so it is passed as the flow's single `prompt` input instead of being
      // silently discarded as an unparseable string.
      const draft = input.trim();
      const params = draft
        ? (/(^|\s)[A-Za-z_][\w-]*=/.test(draft) ? draft : `prompt=${JSON.stringify(draft)}`)
        : undefined;
      void invokeGraph(pendingGraph.name, pendingGraph.version, params).then((ok) => {
        if (ok) setPendingGraph(null);
      });
      return;
    }
    const graphToken = input.trim().match(/^@graph:([\w.-]+)(?:@(\d+))?(?:\s+([\s\S]+))?$/);
    if (graphToken) {
      void invokeGraph(graphToken[1], graphToken[2] ? Number(graphToken[2]) : undefined, graphToken[3]);
      return;
    }

    if (!policyId && !selectedHeroId) {
      agent.setError(`The ${permissionMode} permission policy is unavailable.`);
      return;
    }

    // Slash expansion gate: intercept drafts starting with "/".
    if (input.startsWith("/") && expandedVersion !== draftVersion && selectedProject) {
      const outcome = await expandDraftOrFallback(input, {
        project: selectedProject, session: selectedSession, draftVersion,
      }, t("composer.error.expandTemplate"));
      if (!outcome) return; // aborted or stale
      if (outcome.status === "matched") {
        if (outcome.diagnostics.some((d) => d.code === "arguments_fallback")) {
          setExpandDiag(t("composer.expand.argumentsFallback"));
        }
        return;
      }
      if (outcome.status === "fallthrough") {
        // Fall through: send the original draft as a normal message.
        void sendTurn(input, policyId ?? "");
      }
      return;
    }

    void sendTurn(input, policyId ?? "");
  }, [selectedSession, input, pendingImage, textAttachments.length, policyId, permissionMode, pendingGraph,
     agent, sendTurn, selectedProject, selectedHeroId, expandedVersion, draftVersion, invokeGraph, expandDraftOrFallback, setExpandDiag, t]);

  const steer = useCallback(async () => {
    if (!agent.activeRunID || !input.trim()) return;
    if (agent.questionPending) {
      agent.setError(t("composer.answerQuestionFirst"));
      return;
    }

    // Same slash expansion gate for steer.
    if (input.startsWith("/") && expandedVersion !== draftVersion && selectedProject) {
      const outcome = await expandDraftOrFallback(input, {
        project: selectedProject, session: selectedSession, draftVersion,
      }, t("composer.error.expand"));
      if (!outcome) return; // aborted or stale
      if (outcome.status === "matched") return;
      if (outcome.status === "fallthrough") {
        const text = input;
        setInputVersioned("");
        const queued = await agent.steer(text);
        if (!queued) setInputVersioned(text);
      }
      return;
    }

    const text = input;
    setInputVersioned("");
    const queued = await agent.steer(text);
    if (!queued) setInputVersioned(text);
  }, [agent, input, selectedProject, selectedSession, expandedVersion, draftVersion, setInputVersioned, expandDraftOrFallback, t]);

  const steerText = useCallback(async (text: string): Promise<boolean> => {
    if (!agent.activeRunID || !text.trim()) return false;
    if (agent.questionPending) {
      agent.setError(t("composer.answerQuestionFirst"));
      return false;
    }
    return agent.steer(text);
  }, [agent, t]);

  const followUp = useCallback(async () => {
    if (!agent.activeRunID || !input.trim()) return;
    const text = input;
    setInputVersioned("");
    const { queued, runEnded } = await agent.followUp(text);
    if (queued) return;
    // The run ended between click and submit: send as a normal new turn.
    if (runEnded && selectedSession) {
      void sendTurn(text, policyId ?? "");
      return;
    }
    setInputVersioned(text);
  }, [agent, input, sendTurn, policyId, selectedSession, setInputVersioned]);

  const selectModel = useCallback((modelId: string) => {
    if (!selectedSession) return;
    // Optimistic seat, then PATCH so a refresh keeps the choice — dsh
    // session.selectModel is the durable equivalent.
    setModelOverrides((current) => ({ ...current, [selectedSession]: modelId }));
    void apiFetch<Session>(`/v1/sessions/${encodeURIComponent(selectedSession)}`, {
      method: "PATCH",
      body: JSON.stringify({ defaultModelProfileId: modelId }),
    }).then(() => {
      if (selectedSessionRef.current !== selectedSession) return;
      void agent.refreshSelectedSession();
    }).catch((reason) => {
      if (selectedSessionRef.current === selectedSession) {
        agent.setError(errorMessage(reason, t("composer.error.selectModel")));
      }
    });
  }, [agent, selectedSession, t]);

  const startCompaction = useCallback(async () => {
    if (!selectedSession || agent.activeRunID) return;
    const session = await agent.refreshSelectedSession();
    if (!session?.activeLeafMessageId) {
      agent.setError(t("composer.error.noHistoryToCompact"));
      return;
    }
    setCompactionPrompt({ open: true, instructions: "", busy: false });
  }, [agent, selectedSession, t]);

  const confirmCompaction = useCallback(async () => {
    if (!selectedSession || agent.activeRunID) return;
    const instructions = compactionPrompt.instructions.trim();
    setCompactionPrompt((current) => ({ ...current, busy: true }));
    try {
      const session = await agent.refreshSelectedSession();
      if (!session?.activeLeafMessageId) {
        agent.setError(t("composer.error.noHistoryToCompact"));
        setCompactionPrompt({ open: false, instructions: "", busy: false });
        return;
      }
      const submission = await apiFetch<CompactionSubmission>(`/v1/sessions/${encodeURIComponent(selectedSession)}/compactions`, {
        method: "POST", headers: { "Idempotency-Key": genId() },
        body: JSON.stringify({ baseMessageId: session.activeLeafMessageId, instructions }),
      });
      const run = await apiFetch<AgentRun>(`/v1/runs/${encodeURIComponent(submission.runId)}`);
      agent.setError(null);
      setCompactionPrompt({ open: false, instructions: "", busy: false });
      void agent.watchRun(run);
    } catch (reason) {
      agent.setError((reason as Error).message);
      setCompactionPrompt((current) => ({ ...current, busy: false }));
    }
  }, [agent, compactionPrompt.instructions, selectedSession, t]);

  const cancelCompaction = useCallback(() => {
    setCompactionPrompt((current) =>
      current.busy ? current : { open: false, instructions: "", busy: false });
  }, []);

  const composer: ComposerView = {
    sessionId: selectedSession,
    activeLeafMessageId: sessionRecord?.activeLeafMessageId,
    input,
    setInput: setInputVersioned,
    pendingImage,
    clearPendingImage,
    uploadImage: (file) => void uploadImage(file),
    textAttachments,
    removeTextAttachment,
    attachFiles: (files) => void attachFiles(files),
    models: settings.models.filter((model) => model.status === "active"),
    providers: settings.providers,
    selectedModelId,
    setSelectedModelId: selectModel,
    thinkingEffort,
    setThinkingEffort,
    heroes,
    selectedHeroId,
    setSelectedHeroId,
    permissionMode,
    displayedPermissionMode: displayedPermissionMode(),
    permissionReady: Boolean(policyId),
    setPermissionMode,
    compactSession: () => void startCompaction(),
    compaction: {
      open: compactionPrompt.open,
      instructions: compactionPrompt.instructions,
      busy: compactionPrompt.busy,
      setInstructions: (value) => setCompactionPrompt((current) => ({ ...current, instructions: value })),
      confirm: () => void confirmCompaction(),
      cancel: cancelCompaction,
    },
    promptPanel: {
      templates: promptCatalog.templates,
      heroes: heroes.map((role) => ({ id: role.id, handle: role.handle, name: role.name, description: role.description, icon: role.icon, color: role.color })),
      flows: flowCatalog,
      show: commandPanelOpen && !promptPanelDismissed,
      skills: skillCatalog.skills,
      oneShotLocked,
      pendingSkills,
      pendingGraph,
      toggleSkill: (id: string) => setPendingSkills((current) =>
        current.includes(id) ? current.filter((item) => item !== id) : [...current, id]),
      clearPendingGraph: () => setPendingGraph(null),
      onSelect: (name: string) => {
        setPromptPanelDismissed(false);
        setInputVersioned(`/${name} `);
      },
      onHeroSelect: (heroId: string) => {
        // "" is "no Hero": the pill's remove button clears the target rather than
        // selecting a Hero whose id happens to be empty.
        setSelectedHeroId(heroId === "" ? null : heroId);
        setPromptPanelDismissed(true);
      },
      onFlowSelect: (name: string, version?: number) => {
        // A graph invocation is a pill, not a token in the draft: the message
        // box should contain what the user typed, nothing the UI inserted.
        setPromptPanelDismissed(false);
        setPendingGraph({ name, version });
      },
      onClose: () => setPromptPanelDismissed(true),
      expanding,
      expandDiag,
    },
  };

  return {
    composer,
    actions: { submit, steer, steerText, followUp },
  };
}
