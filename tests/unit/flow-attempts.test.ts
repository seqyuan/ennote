import { describe, expect, it } from "vitest";
import { taskAttempts } from "@/lib/flow-attempts";
import type { components } from "@/lib/worker-api.gen";

type ActivityGroup = components["schemas"]["DelegationActivityGroup"];

function group(id: string, parentToolCallId: string, createdAt: string, child?: {
  childRunId?: string; itemStatus?: string; errorCode?: string; payload?: Record<string, unknown>;
}): ActivityGroup {
  return {
    id, parentToolCallId, strategy: "single", status: "settled", createdAt,
    children: child ? [{
      itemId: `${id}-item`, name: "task", heroHandle: "h", heroDisplayName: "H",
      itemStatus: (child.itemStatus ?? "succeeded") as "succeeded",
      childRunId: child.childRunId, errorCode: child.errorCode, createdAt,
      result: { status: "completed", summary: "ok", payload: child.payload },
    }] : [],
  } as ActivityGroup;
}

const runId = "run-1";

describe("taskAttempts", () => {
  it("returns nothing when no group carries the task prefix", () => {
    const groups = [group("g", "flow:run-1:other:1", "2026-08-07T00:00:00Z")];
    expect(taskAttempts(groups, runId, "produce")).toEqual([]);
  });

  it("orders dispatches oldest first and numbers them from 1", () => {
    // Deliberately out of order: a retry's group can arrive after a newer one in
    // the page, so the helper must sort by createdAt rather than trust order.
    const groups = [
      group("g2", "flow:run-1:produce:200", "2026-08-07T00:10:00Z", { childRunId: "child-2", payload: { v: 2 } }),
      group("g1", "flow:run-1:produce:100", "2026-08-07T00:00:00Z", { childRunId: "child-1", payload: { v: 1 } }),
    ];
    const attempts = taskAttempts(groups, runId, "produce");
    expect(attempts.map((a) => a.ordinal)).toEqual([1, 2]);
    expect(attempts.map((a) => a.groupId)).toEqual(["g1", "g2"]);
    expect(attempts[0].childRunId).toBe("child-1");
    expect(attempts[1].result?.payload).toEqual({ v: 2 });
  });

  it("scopes the prefix to the run and handle, not a substring", () => {
    const groups = [
      group("mine", "flow:run-1:produce:100", "2026-08-07T00:00:00Z"),
      group("other-run", "flow:run-2:produce:100", "2026-08-07T00:00:00Z"),
      group("other-handle", "flow:run-1:produce-x:100", "2026-08-07T00:00:00Z"),
      group("unrelated", "some-other-tool-call", "2026-08-07T00:00:00Z"),
    ];
    expect(taskAttempts(groups, runId, "produce").map((a) => a.groupId)).toEqual(["mine"]);
  });

  it("projects the first child's status and error code", () => {
    const groups = [
      group("g1", "flow:run-1:produce:100", "2026-08-07T00:00:00Z", { itemStatus: "failed", errorCode: "acceptance_failed" }),
    ];
    const [attempt] = taskAttempts(groups, runId, "produce");
    expect(attempt.status).toBe("failed");
    expect(attempt.errorCode).toBe("acceptance_failed");
  });

  it("tolerates a group with no children", () => {
    const groups = [group("g1", "flow:run-1:produce:100", "2026-08-07T00:00:00Z")];
    const [attempt] = taskAttempts(groups, runId, "produce");
    expect(attempt.ordinal).toBe(1);
    expect(attempt.childRunId).toBeUndefined();
    expect(attempt.result).toBeUndefined();
  });
});