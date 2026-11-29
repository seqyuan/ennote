import type { components } from "./worker-api.gen";

export type ToolApprovalRequest = components["schemas"]["ToolApprovalRequest"];
export type ApprovalItem = components["schemas"]["ApprovalItem"] & {
  standingScope?: {
    kind: string;
    scopeVersion: number;
    display: string;
  };
};
export type ActiveRunState = components["schemas"]["ActiveRunState"];
export type AgentRun = components["schemas"]["AgentRun"];
export type ApprovalDecision = "approved" | "rejected";
export type QuestionSpec = components["schemas"]["QuestionSpec"];
export type QuestionAnswer = components["schemas"]["QuestionAnswer"];

export const RISK_KEYS: Record<string, string> = {
  read_only: "conversation.tool.risk.readOnly",
  local_write: "conversation.tool.risk.localWrite",
  shell: "conversation.tool.risk.shell",
  external: "conversation.tool.risk.external",
  delegation: "conversation.tool.risk.delegation",
  sensitive: "conversation.tool.risk.sensitive",
};

export function isPendingApproval(value: ToolApprovalRequest | null | undefined): value is ToolApprovalRequest {
  return Boolean(value && value.status === "pending" && value.kind !== "question" && value.items.length > 0);
}

export function isPendingQuestion(value: ToolApprovalRequest | null | undefined): value is ToolApprovalRequest {
  return Boolean(value && value.status === "pending" && value.kind === "question" && (value.questions?.length ?? 0) > 0);
}
