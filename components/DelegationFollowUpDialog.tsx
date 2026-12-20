"use client";

import { useT } from "@/components/LocaleProvider";

import { MessageSquareMore, Send, X } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useOverlayLayer } from "@/hooks/useOverlayLayer";
import { apiFetch } from "@/lib/worker-api.client";
import type { components } from "@/lib/worker-api.gen";

type DelegationGeneration = components["schemas"]["DelegationGeneration"];

// DelegationFollowUpDialog submits a typed continuation command (input or
// follow-up) for one item. The text draft survives stale responses: on
// conflict the dialog refreshes the group instead of discarding input.
export function DelegationFollowUpDialog({ itemID, itemName, kind, sourceAttemptID, expectedGeneration, onDone }: {
  itemID: string;
  itemName: string;
  kind: "input" | "follow_up";
  sourceAttemptID: string;
  expectedGeneration: number;
  onDone: () => void;
}) {
  const t = useT();
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const inputRef = useRef<HTMLTextAreaElement>(null);

  useOverlayLayer(true, onDone, { dismissOnEscape: !busy });

  useEffect(() => {
    inputRef.current?.focus();
  }, []);

  const command = kind === "input" ? "input" : "follow-up";
  const submit = async () => {
    if (busy || !text.trim()) return;
    setBusy(true);
    setError(null);
    const draft = text;
    try {
      await apiFetch<{ generation: DelegationGeneration }>(
        `/v1/delegation-items/${encodeURIComponent(itemID)}/${command}`,
        { method: "POST", body: JSON.stringify({
          sourceAttemptId: sourceAttemptID, expectedGeneration, text: draft, clientRequestId: crypto.randomUUID(),
        }) },
      );
      onDone();
    } catch (reason) {
      // Stale generation: refresh authoritative state, keep the draft.
      setError((reason as Error).message);
      onDone();
      setText(draft);
    } finally {
      setBusy(false);
    }
  };

  return <div className="follow-up-dialog" role="dialog" aria-label={kind === "input" ? t("delegation.replyAria", { name: itemName }) : t("delegation.followUpAria", { name: itemName })}>
    <div className="follow-up-header">
      <span><MessageSquareMore size={14} aria-hidden="true" />
        {kind === "input" ? t("delegation.reply") : t("delegation.privateFollowUp")}</span>
      <button type="button" className="follow-up-close" aria-label={t("delegation.close")} title={t("delegation.close")}
        onClick={onDone}><X size={14} aria-hidden="true" /></button>
    </div>
    <div className="follow-up-meta">
      <strong>{itemName}</strong>
      <span>generation {expectedGeneration} → {expectedGeneration + 1}</span>
    </div>
    <textarea ref={inputRef} className="follow-up-input" rows={3}
      placeholder={kind === "input" ? t("delegation.replyPlaceholder") : t("delegation.followUpPlaceholder")}
      value={text} onChange={event => setText(event.target.value)} />
    {error && <div className="follow-up-error" role="status">Refreshed: {error}</div>}
    <div className="follow-up-actions">
      <button type="button" className="follow-up-submit" disabled={busy || !text.trim()} onClick={submit}>
        <Send size={13} aria-hidden="true" /> {kind === "input" ? t("delegation.sendReply") : t("delegation.followUp")}
      </button>
    </div>
  </div>;
}
