import { describe, expect, it } from "vitest";
import { consumeHeroDraft, heroDraftFromInline, inlineTasksFromArguments, offerHeroDraft, onHeroDraftOffered } from "@/components/settings/hero-draft-handoff";

describe("inlineTasksFromArguments", () => {
  it("reads inline specs keyed by task name and ignores published-hero tasks", () => {
    const specs = inlineTasksFromArguments({ tasks: [
      { name: "review-auth", inline: { prompt: "Review.", allowedTools: ["read", "grep"], write: true } },
      { name: "explore", hero: "workspace-explorer" },
      { name: "bad", inline: { model: "x" } },
    ] });
    expect(Object.keys(specs)).toEqual(["review-auth"]);
    expect(specs["review-auth"]).toEqual({ prompt: "Review.", model: undefined, allowedTools: ["read", "grep"], write: true });
  });

  it("tolerates missing or malformed arguments", () => {
    expect(inlineTasksFromArguments(undefined)).toEqual({});
    expect(inlineTasksFromArguments({ tasks: "nope" })).toEqual({});
  });
});

describe("heroDraftFromInline", () => {
  it("seeds an unsaved draft with the Host prompt and requested tools", () => {
    const draft = heroDraftFromInline("review-auth", { prompt: "Review.", allowedTools: ["read", "grep"], write: true, model: "provider/m" });
    expect(draft.handle).toBe("review-auth");
    expect(draft.name).toBe("review-auth");
    expect(draft.prompt).toBe("Review.");
    expect(draft.allowedTools).toEqual(["read", "grep"]);
    expect(draft.authority).toBe("write_workspace");
    expect(draft.permissionCeiling).toBe("ask");
    expect(draft.model.ref).toBe("provider/m");
  });

  it("defaults to read-only tools and leaves the model ref empty when inherited", () => {
    const draft = heroDraftFromInline("t", { prompt: "p" });
    expect(draft.authority).toBe("read_only");
    expect(draft.allowedTools).toEqual(["read", "ls", "grep", "find"]);
    expect(draft.model.ref).toBe("");
  });
});

describe("hero draft handoff slot", () => {
  it("delivers to a mounted listener and is consumable once", () => {
    const seen: string[] = [];
    const unsubscribe = onHeroDraftOffered(draft => seen.push(draft.handle));
    const draft = heroDraftFromInline("offered", { prompt: "p" });
    offerHeroDraft(draft);
    expect(seen).toEqual(["offered"]);
    expect(consumeHeroDraft()?.handle).toBe("offered");
    expect(consumeHeroDraft()).toBeNull();
    unsubscribe();
    offerHeroDraft(heroDraftFromInline("late", { prompt: "p" }));
    expect(seen).toEqual(["offered"]);
    expect(consumeHeroDraft()?.handle).toBe("late");
  });
});