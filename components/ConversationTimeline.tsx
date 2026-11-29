"use client";

import { ArchiveRestore } from "lucide-react";
import { ConversationTurn, PendingApprovalBatch } from "@/components/ConversationTurn";
import { useT } from "@/components/LocaleProvider";
import { shortDigest } from "@/lib/run-inspection";
import { RunStatus, type RunStatusProps } from "@/components/RunStatus";
import type { ApprovalDecision, QuestionAnswer, ToolApprovalRequest } from "@/lib/approval";
import type { ConversationNode } from "@/lib/chat-messages";

interface ConversationTimelineProps {
  sessionId: string;
  nodes: ConversationNode[];
  pendingApproval: ToolApprovalRequest | null;
  resolvingApproval: ApprovalDecision | null;
  decideApproval: (decision: ApprovalDecision) => void;
  answeringQuestion?: boolean;
  answerQuestion?: (answers: QuestionAnswer[]) => void;
  runStatus?: RunStatusProps;
  activeLeafMessageId?: string;
  branchDisabled?: boolean;
  createBranch?: (messageId: string) => void;
}

export function ConversationTimeline({ sessionId, nodes, pendingApproval, resolvingApproval, decideApproval,
  answeringQuestion, answerQuestion, runStatus, activeLeafMessageId, branchDisabled, createBranch }: ConversationTimelineProps) {
  let lastTurnIndex = -1;
  for (let index = nodes.length - 1; index >= 0; index -= 1) {
    if (nodes[index].kind === "turn") { lastTurnIndex = index; break; }
  }
  // role="log" announces newly added nodes; aria-relevant="additions" keeps a
  // growing streaming message from being re-read on every delta. The active
  // turn carries aria-busy so its content is announced once it settles.
  return <div className="conversation-list" role="log" aria-live="polite" aria-relevant="additions">
    {nodes.map((node, index) => node.kind === "checkpoint"
      ? <CheckpointSeparator node={node} key={node.id} />
      : <ConversationTurn sessionId={sessionId} turn={node} key={node.id} active={index === lastTurnIndex && Boolean(runStatus?.active)}
          pendingApproval={index === lastTurnIndex ? pendingApproval : null}
          resolvingApproval={resolvingApproval} decideApproval={decideApproval}
          answeringQuestion={answeringQuestion} answerQuestion={answerQuestion}
          branchDisabled={branchDisabled} activeLeafMessageId={activeLeafMessageId} createBranch={createBranch}
          runStatus={index === lastTurnIndex ? runStatus : undefined} />)}
    {lastTurnIndex < 0 && pendingApproval && <div className="orphan-active-flow" aria-busy={Boolean(runStatus?.active) || undefined}>
      <PendingApprovalBatch approval={pendingApproval} resolving={resolvingApproval} decide={decideApproval}
        answering={answeringQuestion} answer={answerQuestion} />
      {runStatus && <RunStatus {...runStatus} />}
    </div>}
  </div>;
}

function CheckpointSeparator({ node }: { node: Extract<ConversationNode, { kind: "checkpoint" }> }) {
  const t = useT();
  return <div className="checkpoint-separator" data-checkpoint-id={node.id}>
    <span className="checkpoint-line" />
    <details>
      <summary><ArchiveRestore size={14} aria-hidden="true" /> {t("checkpoint.title")}
        {node.reclaimedTokens > 0 && <span>{t("checkpoint.reclaimed", { count: node.reclaimedTokens.toLocaleString() })}</span>}
      </summary>
      <div>{node.summary}</div>
      {/* A compaction Run has no concatenated prompt to show, so its instruction
          identity is shown instead: which summary contract produced this
          checkpoint, and the digest binding that contract to its source. */}
      <div className="checkpoint-identity">
        <span>{`${t("checkpoint.promptVersion")}: ${node.promptVersion}`}</span>
        {node.summaryContractDigest !== "" && <span title={node.summaryContractDigest}>
          {`${t("checkpoint.contract")}: ${shortDigest(node.summaryContractDigest, 8)}`}
        </span>}
      </div>
    </details>
    <span className="checkpoint-line" />
  </div>;
}
