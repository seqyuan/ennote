import { describe, expect, it } from "vitest";
import { isValidHandle, nextDefaultMode, slugifyHandle } from "@/components/settings/HeroesSettings";

describe("slugifyHandle", () => {
  it("lowercases and hyphenates a display name", () => {
    expect(slugifyHandle("Report Writer")).toBe("report-writer");
  });

  it("collapses runs of separators and trims the edges", () => {
    expect(slugifyHandle("  Hello   World  ")).toBe("hello-world");
  });

  it("prefixes a leading digit so the handle starts with a letter", () => {
    expect(slugifyHandle("3D Printer")).toBe("hero-3d-printer");
  });

  it("returns empty for a name with no ascii letters", () => {
    expect(slugifyHandle("中文名字")).toBe("");
  });

  it("returns empty when the result would be shorter than two characters", () => {
    expect(slugifyHandle("A")).toBe("");
    expect(slugifyHandle("")).toBe("");
  });

  it("keeps a two-character name", () => {
    expect(slugifyHandle("Ab")).toBe("ab");
  });

  it("normalises underscores to hyphens", () => {
    expect(slugifyHandle("a_b")).toBe("a-b");
  });

  it("caps the handle at 32 characters and stays valid", () => {
    const slug = slugifyHandle("a".repeat(60));
    expect(slug.length).toBeLessThanOrEqual(32);
    expect(isValidHandle(slug)).toBe(true);
  });
});

describe("isValidHandle", () => {
  it("mirrors the Worker handle pattern", () => {
    expect(isValidHandle("report-writer")).toBe(true);
    expect(isValidHandle("a_b-c")).toBe(true);
    expect(isValidHandle("ab")).toBe(true);
  });

  it("rejects uppercase, a leading digit, and a single character", () => {
    expect(isValidHandle("Report")).toBe(false);
    expect(isValidHandle("1abc")).toBe(false);
    expect(isValidHandle("a")).toBe(false);
    expect(isValidHandle("")).toBe(false);
  });

  it("enforces the 32-character ceiling", () => {
    expect(isValidHandle(`a${"b".repeat(31)}`)).toBe(true);
    expect(isValidHandle(`a${"b".repeat(32)}`)).toBe(false);
  });
});

describe("nextDefaultMode", () => {
  it("picks the first allowed mode in canonical order", () => {
    expect(nextDefaultMode(["task_only", "room"])).toBe("room");
    expect(nextDefaultMode(["fresh", "reply"])).toBe("reply");
  });

  it("returns the only allowed mode when there is one", () => {
    expect(nextDefaultMode(["task_only"])).toBe("task_only");
  });

  it("falls back to room for an empty list", () => {
    expect(nextDefaultMode([])).toBe("room");
  });
});
