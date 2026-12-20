"use client";

import { ArrowLeft, Bot, Loader2, Send } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useT } from "@/components/LocaleProvider";
import type { ModelOption } from "@/components/graphs/types";
import { apiFetch } from "@/lib/worker-api.client";
import type { components } from "@/lib/worker-api.gen";
import { HeroConfirmDialog } from "./HeroDialogs";
import { HeroDraftCard } from "./HeroDraftCard";
import type { HeroDocument } from "./hero-model";

type HeroBuilderThread = components["schemas"]["HeroBuilderThread"];

/**
 * The conversational Hero-creation surface: a model select, a message thread, a
 * composer, and the draft card each turn produces.
 *
 * It owns the thread's client state but no business authority — creating the
 * Hero still happens in the form via onContinue → the existing draft flow. The
 * thread id is held by the parent so re-entering Generate within the view resumes
 * the same conversation; leaving the view drops it (the file thread is GC'd).
 */
export function HeroBuilderPanel({ models, threadId, onThreadId, onContinue, onBack, setError }: {
  models: ModelOption[];
  threadId: string | null;
  onThreadId: (id: string | null) => void;
  onContinue: (document: HeroDocument) => void;
  onBack: () => void;
  setError: (message: string | null) => void;
}) {
  const t = useT();
  const [thread, setThread] = useState<HeroBuilderThread | null>(null);
  const [modelId, setModelId] = useState("");
  const [instruction, setInstruction] = useState("");
  const [busy, setBusy] = useState<"loading" | "sending" | null>(null);
  const [leaving, setLeaving] = useState(false);
  // The draft card's effective (hand-edited) document, carried as prompt context
  // on the next turn so a refine keeps the author's manual edits.
  const currentDocument = useRef<HeroDocument | null>(null);
  const handleDocumentChange = useCallback((document: HeroDocument) => { currentDocument.current = document; }, []);
  // Captured once so informing the parent of a newly created thread id does not
  // re-trigger the fetch (a second fetch would race the composer under load).
  const initialThreadId = useRef(threadId);

  useEffect(() => {
    let cancelled = false;
    const timer = window.setTimeout(() => {
      void (async () => {
        setBusy("loading");
        try {
          const id = initialThreadId.current;
          const next = id
            ? await apiFetch<HeroBuilderThread>(`/v1/global-heroes/builder/threads/${encodeURIComponent(id)}`)
            : await apiFetch<HeroBuilderThread>("/v1/global-heroes/builder/threads", { method: "POST" });
          if (cancelled) return;
          setThread(next);
          onThreadId(next.id);
          setModelId(next.modelProfileId || "");
          setError(null);
        } catch (reason) {
          if (!cancelled) setError((reason as Error).message);
        } finally {
          if (!cancelled) setBusy(null);
        }
      })();
    }, 0);
    return () => { cancelled = true; window.clearTimeout(timer); };
    // Runs once per mount; re-entering Generate remounts with the parent's id.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // The catalog can land after the builder mounts; derive the effective selection
  // at render so the composer enables as soon as a model exists, no effect needed.
  const activeModelId = modelId || models[0]?.model.id || "";

  const send = async () => {
    if (!instruction.trim() || !activeModelId || busy || !thread) return;
    setBusy("sending");
    try {
      const next = await apiFetch<HeroBuilderThread>(`/v1/global-heroes/builder/threads/${encodeURIComponent(thread.id)}/messages`, {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ modelProfileId: activeModelId, instruction: instruction.trim(), currentDocument: currentDocument.current ?? undefined }),
      });
      setThread(next);
      setInstruction("");
      setError(null);
    } catch (reason) {
      // A failed turn keeps the input so the author can retry or rephrase.
      setError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  };

  const discard = async () => {
    setLeaving(false);
    if (thread) {
      try {
        await apiFetch(`/v1/global-heroes/builder/threads/${encodeURIComponent(thread.id)}`, { method: "DELETE" });
      } catch { /* best-effort: GC collects an abandoned thread regardless */ }
    }
    onThreadId(null);
    onBack();
  };

  const requestBack = () => {
    if ((thread?.messages.length ?? 0) > 0) setLeaving(true);
    else { onThreadId(null); onBack(); }
  };

  return (
    <div className="hero-builder">
      <header className="hero-builder-header">
        <button type="button" className="global-hero-back" onClick={requestBack}><ArrowLeft size={17} /> {t("settings.heroes.back")}</button>
        <div><strong>{t("settings.heroes.builder.title")}</strong><p className="global-hero-hint">{t("settings.heroes.builder.desc")}</p></div>
      </header>
      <label className="hero-builder-model">{t("settings.heroes.builder.model")}
        <select value={activeModelId} onChange={(event) => setModelId(event.target.value)} disabled={Boolean(busy)}>
          {models.map((option) => <option key={option.model.id} value={option.model.id}>{option.label}</option>)}
        </select>
      </label>
      <div className="hero-builder-messages" aria-live="polite">
        {busy === "loading" && <div className="hero-builder-loading"><Loader2 className="spin" size={16} /> {t("settings.heroes.builder.loading")}</div>}
        {thread?.messages.map((message) => <div key={message.id} className={`hero-builder-message is-${message.role}`}>
          <span>{t(message.role === "user" ? "settings.heroes.builder.you" : "settings.heroes.builder.assistant")}</span>
          <p>{message.content}</p>
        </div>)}
        {!busy && (thread?.messages.length ?? 0) === 0 && <div className="hero-builder-intro"><Bot size={22} /><p>{t("settings.heroes.builder.intro")}</p></div>}
        {thread?.proposal && <HeroDraftCard key={thread.proposal.id} proposal={thread.proposal} busy={Boolean(busy)} onContinue={onContinue} onDocumentChange={handleDocumentChange} />}
      </div>
      <div className="hero-builder-composer">
        <textarea value={instruction} onChange={(event) => setInstruction(event.target.value)} aria-label={t("settings.heroes.builder.inputAria")} placeholder={t("settings.heroes.builder.placeholder")} disabled={Boolean(busy) || !activeModelId}
          onKeyDown={(event) => { if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) void send(); }} />
        <button type="button" onClick={() => void send()} disabled={!instruction.trim() || !activeModelId || Boolean(busy)} aria-label={t("settings.heroes.builder.sendAria")}>
          {busy === "sending" ? <Loader2 className="spin" size={17} /> : <Send size={17} />}
        </button>
      </div>
      {leaving && <HeroConfirmDialog title={t("settings.heroes.builder.leaveTitle")} body={t("settings.heroes.builder.leaveBody")}
        confirmLabel={t("settings.heroes.builder.leaveConfirm")} destructive onConfirm={() => void discard()} onCancel={() => setLeaving(false)} />}
    </div>
  );
}
