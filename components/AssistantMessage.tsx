"use client";

import { useT } from "@/components/LocaleProvider";

import { memo } from "react";
import { Bot, ImageIcon } from "lucide-react";
import { MessageActions } from "@/components/MessageActions";
import { MessageView } from "@/components/MessageView";
import { ThinkingBlock } from "@/components/ThinkingBlock";
import type { AssistantStep, TurnMetric } from "@/lib/chat-messages";

interface AssistantMessageProps {
  step: AssistantStep;
  activeLeafMessageId?: string;
  branchDisabled?: boolean;
  createBranch?: (messageId: string) => void;
  /** Turn footer metrics, attached only to the turn's last assistant step. */
  metrics?: TurnMetric;
  /** First assistant step in the turn: renders the speaker row. */
  isFirst?: boolean;
  /** Last assistant step in the turn: renders as the final answer. */
  isFinal?: boolean;
}

export const AssistantMessage = memo(function AssistantMessage({ step, activeLeafMessageId, branchDisabled, createBranch, metrics, isFirst = true, isFinal = true }: AssistantMessageProps) {
  const t = useT();
  const heroSpeaker = step.speaker?.kind === "hero";
  const label = step.speaker?.handle ? `@${step.speaker.handle}` : (step.speaker?.displayName || t("conversation.speaker.host"));
  const modelName = step.speaker?.modelName;
  const copyText = step.blocks.filter(block => block.kind === "text").map(block => block.text).join("\n\n");
  return <section className="assistant-step" data-message-id={step.sourceMessageId}
    data-variant={isFinal ? undefined : "commentary"}
    data-continuation={isFirst ? undefined : "true"}>
    {isFirst && <div className={heroSpeaker ? "assistant-speaker role" : "assistant-speaker"}>
      <span style={step.speaker?.color ? { color: step.speaker.color } : undefined}><Bot size={13} aria-hidden="true" /></span>
      <strong>{label}</strong>{heroSpeaker && <small>{t("message.roleLabel")}</small>}{modelName && <small className="assistant-model">{modelName}</small>}
    </div>}
    {step.blocks.map((block, index) => {
      if (block.kind === "text") return <MessageView key={index} text={block.text} />;
      if (block.kind === "thinking") return <ThinkingBlock key={index} text={block.text} />;
      if (block.kind === "image") return <div className="image-reference" key={index}>
        <ImageIcon size={15} aria-hidden="true" /> {t("message.imageSize", { width: block.width, height: block.height })}
      </div>;
      return <details className="image-description" key={index}>
        <summary>{t("message.imageDescription")}</summary><div>{block.text}</div>
      </details>;
    })}
    <MessageActions text={copyText} time={step.createdAt}
      runMs={metrics?.runMs} ttftMs={metrics?.ttftMs} tokensPerSecond={metrics?.tokensPerSecond}
      branchMessageId={step.sourceMessageId !== activeLeafMessageId ? step.sourceMessageId : undefined}
      branchDisabled={branchDisabled} onBranch={createBranch} />
  </section>;
});
