import { describe, expect, it } from "vitest";
import {
  beginGroupVersion,
  isCurrentGroupVersion,
  loadingGroup,
  type SidebarProjectGroup,
} from "@/hooks/useSidebarProjectGroups";
import type { Session } from "@/components/settings/types";

function session(id: string): Session {
  return {
    id,
    projectId: "p1",
    title: id,
    status: "active",
    mode: "hosted",
    createdAt: "2026-12-21T00:00:00Z",
    updatedAt: "2026-12-21T00:00:00Z",
  };
}

describe("sidebar group response versions", () => {
  // The periodic refresh calls loadProject for every group in one tick. With a
  // single shared counter only the last group's response survived, so the current
  // project's session list was blanked every 30s and never recovered.
  it("keeps every project's in-flight response valid when several load in one tick", () => {
    const versions = new Map<string, number>();
    const current = beginGroupVersion(versions, "current");
    const pinnedA = beginGroupVersion(versions, "pinned-a");
    const pinnedB = beginGroupVersion(versions, "pinned-b");

    expect(isCurrentGroupVersion(versions, "current", current)).toBe(true);
    expect(isCurrentGroupVersion(versions, "pinned-a", pinnedA)).toBe(true);
    expect(isCurrentGroupVersion(versions, "pinned-b", pinnedB)).toBe(true);
  });

  it("still rejects a superseded response for the same project", () => {
    const versions = new Map<string, number>();
    const first = beginGroupVersion(versions, "p1");
    const second = beginGroupVersion(versions, "p1");

    expect(isCurrentGroupVersion(versions, "p1", first)).toBe(false);
    expect(isCurrentGroupVersion(versions, "p1", second)).toBe(true);
  });

  it("rejects a response for a project that never started a load", () => {
    const versions = new Map<string, number>();
    beginGroupVersion(versions, "p1");

    expect(isCurrentGroupVersion(versions, "p2", 1)).toBe(false);
  });
});

describe("loadingGroup", () => {
  const loaded: SidebarProjectGroup = {
    projectId: "p1",
    projectName: "One",
    sessions: [session("s1")],
    loading: false,
    error: null,
  };

  it("keeps the sessions already on screen while a refresh is in flight", () => {
    const next = loadingGroup(loaded, "p1", "One");

    expect(next.sessions).toEqual(loaded.sessions);
    expect(next.loading).toBe(false);
  });

  it("shows loading only for a group with nothing loaded yet", () => {
    const next = loadingGroup(undefined, "p1", "One");

    expect(next.sessions).toEqual([]);
    expect(next.loading).toBe(true);
  });

  it("clears a previous error when a new load starts", () => {
    const failed: SidebarProjectGroup = { ...loaded, error: "HTTP 500" };

    expect(loadingGroup(failed, "p1", "One").error).toBeNull();
  });

  it("follows the project name when it was renamed", () => {
    expect(loadingGroup(loaded, "p1", "Renamed").projectName).toBe("Renamed");
  });
});