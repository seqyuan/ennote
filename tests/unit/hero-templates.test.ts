import { describe, expect, it } from "vitest";
import { HERO_TEMPLATES, heroFromTemplate } from "@/components/settings/hero-templates";
import { allowsEveryTool, isValidHandle } from "@/components/settings/hero-model";

const copy = { name: "Code reviewer", description: "Reviews a change", prompt: "Review it." };

// A template is a seed, not a saved Hero: it fills the fields that decide what
// the Hero can do, leaves the rest at the defaults, and the author still has to
// press Create.
describe("heroFromTemplate", () => {
  it("carries the template's allowlist, ceiling, and authority", () => {
    const reviewer = HERO_TEMPLATES.find((template) => template.id === "code-review");
    if (!reviewer) throw new Error("code-review template missing");

    const document = heroFromTemplate(reviewer, "openai/gpt-5", copy);

    expect(document.allowedTools).toEqual(["read", "ls", "grep", "find", "git_readonly"]);
    expect(document.permissionCeiling).toBe("discuss");
    expect(document.authority).toBe("read_only");
  });

  it("takes the author-facing text from the caller, not the template", () => {
    const document = heroFromTemplate(HERO_TEMPLATES[0], "openai/gpt-5", copy);

    expect(document.name).toBe("Code reviewer");
    expect(document.description).toBe("Reviews a change");
    expect(document.prompt).toBe("Review it.");
  });

  it("keeps the model the caller supplies", () => {
    expect(heroFromTemplate(HERO_TEMPLATES[0], "anthropic/claude", copy).model.ref).toBe("anthropic/claude");
  });

  it("copies the allowlist so a later edit cannot mutate the template", () => {
    const document = heroFromTemplate(HERO_TEMPLATES[0], "openai/gpt-5", copy);
    document.allowedTools.push("bash");

    expect(HERO_TEMPLATES[0].document.allowedTools).not.toContain("bash");
  });
});

describe("HERO_TEMPLATES", () => {
  it("gives every template a valid ASCII handle", () => {
    for (const template of HERO_TEMPLATES) {
      expect(isValidHandle(template.handle), template.id).toBe(true);
    }
  });

  it("never seeds an empty allowlist, which the Worker reads as every tool allowed", () => {
    for (const template of HERO_TEMPLATES) {
      expect(allowsEveryTool(template.document.allowedTools), template.id).toBe(false);
    }
  });

  // A read_only Hero with write tools, or a write_workspace Hero that asks for
  // nothing, would be a template whose two settings contradict each other.
  it("keeps authority and tools consistent within a template", () => {
    for (const template of HERO_TEMPLATES) {
      const writes = template.document.allowedTools.some((tool) => ["write", "edit", "exec", "bash"].includes(tool));
      expect(writes, template.id).toBe(template.document.authority === "write_workspace");
    }
  });

  it("uses a handle no other template uses", () => {
    const handles = HERO_TEMPLATES.map((template) => template.handle);
    expect(new Set(handles).size).toBe(handles.length);
  });
});
