import { describe, expect, it } from "vitest";
import { diffHeroDocuments } from "@/components/settings/HeroesSettings";
import { defaultHero } from "@/components/settings/hero-model";

// The conflict dialog compares the reader's document against the one on disk.
// Printing two raw JSON blobs made that a job for the eye; the rows below are
// what the reader was looking for.
describe("diffHeroDocuments", () => {
  const base = defaultHero("reviewer", "Reviewer", "openai/gpt-5");

  it("reports nothing when both documents match", () => {
    expect(diffHeroDocuments(base, { ...base })).toEqual([]);
  });

  it("reports a changed text field with both values readable", () => {
    const rows = diffHeroDocuments({ ...base, prompt: "mine" }, { ...base, prompt: "theirs" });

    expect(rows).toEqual([{ field: "prompt", mine: "mine", disk: "theirs" }]);
  });

  it("reports a changed structured field as compact JSON", () => {
    const rows = diffHeroDocuments(
      { ...base, allowedTools: ["read"] },
      { ...base, allowedTools: ["read", "grep"] },
    );

    expect(rows).toHaveLength(1);
    expect(rows[0].field).toBe("allowedTools");
    expect(rows[0].mine).toBe('["read"]');
    expect(rows[0].disk).toBe('["read","grep"]');
  });

  it("reports only the fields that differ", () => {
    const rows = diffHeroDocuments(
      { ...base, name: "A", description: "same" },
      { ...base, name: "B", description: "same" },
    );

    expect(rows.map((row) => row.field)).toEqual(["name"]);
  });

  it("keeps the field name the file uses", () => {
    const rows = diffHeroDocuments(
      { ...base, permissionCeiling: "auto" },
      { ...base, permissionCeiling: "discuss" },
    );

    expect(rows[0].field).toBe("permissionCeiling");
  });

  it("reports a changed numeric field as text", () => {
    const rows = diffHeroDocuments({ ...base, maxLoopIterations: 12 }, base);

    expect(rows).toEqual([{ field: "maxLoopIterations", mine: "12", disk: "8" }]);
  });
});
