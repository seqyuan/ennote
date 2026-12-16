import { describe, expect, it } from "vitest";
import { isModelRefAvailable } from "@/components/settings/HeroesSettings";

// Regression: a stored model ref that left the active catalog made the select
// fall back to its first option, so the screen showed a model the file did not
// hold — and the next save could commit that divergence. The editors now ask
// this predicate before rendering the select and before every save.
describe("isModelRefAvailable", () => {
  const options = [{ ref: "openai/gpt-5" }, { ref: "anthropic/claude" }];

  it("accepts a ref the catalog lists", () => {
    expect(isModelRefAvailable(options, "openai/gpt-5")).toBe(true);
  });

  it("rejects a ref the catalog no longer lists", () => {
    expect(isModelRefAvailable(options, "openai/removed-model")).toBe(false);
  });

  it("rejects any ref while the catalog is empty (loading or all inactive)", () => {
    expect(isModelRefAvailable([], "openai/gpt-5")).toBe(false);
  });

  it("matches the full provider/model ref, not a prefix", () => {
    expect(isModelRefAvailable(options, "openai")).toBe(false);
  });
});