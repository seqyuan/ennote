import type { components } from "@/lib/worker-api.gen";

type ActivityGroup = components["schemas"]["DelegationActivityGroup"];
type TerminalResult = components["schemas"]["DelegationTerminalResult"];

/**
 * One dispatch of a flow task. Every dispatch — first run and each retry — opens
 * a fresh delegation group whose parentToolCallId is `flow:<runId>:<handle>:<ns>`,
 * so the groups carrying that prefix are the task's attempt sequence in order.
 */
export interface FlowTaskAttempt {
  ordinal: number;
  groupId: string;
  createdAt: string;
  childRunId?: string;
  status?: string;
  result?: TerminalResult;
  errorCode?: string;
}

/**
 * The attempt history of one task, oldest first.
 *
 * This reads the delegation substrate the Worker already retains rather than a
 * new history API: node checkpoints are latest-only (a retry clears the previous
 * output), but each dispatch's group and terminal result survive. A fan-out task
 * has many children per group; per-instance comparison is out of scope here, so
 * the caller only asks for single-child tasks and this projects the first child.
 */
export function taskAttempts(
  groups: readonly ActivityGroup[],
  runId: string,
  handle: string,
): FlowTaskAttempt[] {
  const prefix = `flow:${runId}:${handle}:`;
  return groups
    .filter((group) => group.parentToolCallId.startsWith(prefix))
    .sort((a, b) => (a.createdAt < b.createdAt ? -1 : a.createdAt > b.createdAt ? 1 : 0))
    .map((group, index) => {
      const child = group.children[0];
      return {
        ordinal: index + 1,
        groupId: group.id,
        createdAt: group.createdAt,
        childRunId: child?.childRunId,
        status: child?.itemStatus,
        result: child?.result,
        errorCode: child?.errorCode,
      };
    });
}