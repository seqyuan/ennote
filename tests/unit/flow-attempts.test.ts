import { describe, expect, it } from "vitest";
import { taskAttempts, runArtifactRefs } from "@/lib/flow-attempts";
import type { components } from "@/lib/worker-api.gen";

type ActivityGroup = components["schemas"]["DelegationActivityGroup"];
type ArtifactReference = components["schemas"]["ArtifactReference"];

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

const ref = (artifactId: string, name = artifactId): ArtifactReference =>
  ({ artifactId, name, kind: "text", mimeType: "text/markdown", sizeBytes: 0, sha256: "x" });

/** A flow dispatch group whose children carry recorded artifactRefs. */
function artifactGroup(id: string, parentToolCallId: string, createdAt: string, refsPerChild: ArtifactReference[][]): ActivityGroup {
  return {
    id, parentToolCallId, strategy: "single", status: "settled", createdAt,
    children: refsPerChild.map((refs, index) => ({
      itemId: `${id}-item-${index}`, name: "task", heroHandle: "h", heroDisplayName: "H",
      itemStatus: "succeeded", childRunId: `${id}-child-${index}`, createdAt,
      result: { status: "completed", summary: "ok", artifactRefs: refs },
    })),
  } as ActivityGroup;
}

describe("runArtifactRefs", () => {
  it("gather artifacts across tasks in creation order", () => {
    const groups = [
      artifactGroup("g2", "flow:run-1:report:100", "2026-08-07T00:10:00Z", [[ref("report.md")]]),
      artifactGroup("g1", "flow:run-1:inspect:100", "2026-08-07T00:00:00Z", [[ref("samples.csv")]]),
    ];
    expect(runArtifactRefs(groups, runId).map((r) => r.artifactId)).toEqual(["samples.csv", "report.md"]);
  });

  it("deduplicates a republished artifact by id", () => {
    const groups = [
      artifactGroup("g1", "flow:run-1:report:100", "2026-08-07T00:00:00Z", [[ref("report.md")]]),
      artifactGroup("g2", "flow:run-1:report:200", "2026-08-07T00:10:00Z", [[ref("report.md")]]),
    ];
    expect(runArtifactRefs(groups, runId)).toHaveLength(1);
  });

  it("collects every fan-out instance's artifacts", () => {
    const groups = [
      artifactGroup("g1", "flow:run-1:scan:100", "2026-08-07T00:00:00Z", [[ref("a.csv")], [ref("b.csv")], [ref("a.csv")]]),
    ];
    expect(runArtifactRefs(groups, runId).map((r) => r.artifactId)).toEqual(["a.csv", "b.csv"]);
  });

  it("ignores groups of another run or another tool", () => {
    const groups = [
      artifactGroup("mine", "flow:run-1:report:100", "2026-08-07T00:00:00Z", [[ref("report.md")]]),
      artifactGroup("other-run", "flow:run-2:report:100", "2026-08-07T00:00:00Z", [[ref("other.md")]]),
      artifactGroup("other-tool", "delegation:xyz", "2026-08-07T00:00:00Z", [[ref("deleg.md")]]),
    ];
    expect(runArtifactRefs(groups, runId).map((r) => r.artifactId)).toEqual(["report.md"]);
  });

  it("returns nothing when no task published an artifact", () => {
    const groups = [artifactGroup("g1", "flow:run-1:inspect:100", "2026-08-07T00:00:00Z", [[]])];
    expect(runArtifactRefs(groups, runId)).toEqual([]);
  });
});