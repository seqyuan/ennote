import { describe, expect, it } from "vitest";
import {
  emptyMiniStatus,
  miniStatusKey,
  parseMiniStatus,
  serializeMiniStatus,
} from "@/lib/mini-status";

describe("mini status preference", () => {
  it("keys preferences by project", () => {
    expect(miniStatusKey("p1")).toBe("ennote:mini-status:v1:p1");
    expect(miniStatusKey("p2")).not.toBe(miniStatusKey("p1"));
  });

  it("defaults to visible", () => {
    expect(emptyMiniStatus()).toEqual({ hidden: false });
    expect(parseMiniStatus(null)).toEqual({ hidden: false });
  });

  it("round-trips the hidden flag", () => {
    expect(parseMiniStatus(serializeMiniStatus({ hidden: true }))).toEqual({ hidden: true });
    expect(parseMiniStatus(serializeMiniStatus({ hidden: false }))).toEqual({ hidden: false });
  });

  it("falls back to visible on a malformed or foreign payload", () => {
    expect(parseMiniStatus("{")).toEqual({ hidden: false });
    expect(parseMiniStatus(JSON.stringify({ hidden: "yes" }))).toEqual({ hidden: false });
    expect(parseMiniStatus(JSON.stringify({ other: true }))).toEqual({ hidden: false });
  });

  it("normalises a non-boolean hidden on serialize", () => {
    expect(JSON.parse(serializeMiniStatus({ hidden: true }))).toEqual({ hidden: true });
  });
});