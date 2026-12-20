// Preset Hero shapes offered when creating one. A template is only a starting
// point: it fills the fields that decide what the Hero can do (tools, ceiling,
// authority, loop budget) and a prompt, and the author adjusts everything
// before the first save.
//
// Only identifiers live here — the handle, the tool names, the icon and colour.
// Name, description and prompt are reader-facing copy and come from the locales
// under settings.heroes.template.<id>.*, so this module stays clean for the
// hardcoded-copy guard.

import { defaultHero, type HeroDocument } from "./hero-model";

export interface HeroTemplate {
  /** Also the locale key segment: settings.heroes.template.<id>.* */
  id: string;
  /** A valid ASCII handle — names are translated, handles cannot be. */
  handle: string;
  document: Pick<HeroDocument, "icon" | "color" | "authority" | "permissionCeiling" | "allowedTools">;
}

export const HERO_TEMPLATES: HeroTemplate[] = [
  {
    id: "code-review",
    handle: "code-reviewer",
    // Reviews read; it may not write. Looking at git state is part of a review,
    // so git_readonly is in and write/edit/exec are out.
    document: {
      icon: "bot", color: "neutral", authority: "read_only", permissionCeiling: "discuss",
      allowedTools: ["read", "ls", "grep", "find", "git_readonly"],
    },
  },
  {
    id: "research",
    handle: "researcher",
    // Reads and fetches the web; still may not touch the Workspace.
    document: {
      icon: "bot", color: "neutral", authority: "read_only", permissionCeiling: "discuss",
      allowedTools: ["read", "ls", "grep", "find", "web_fetch"],
    },
  },
  {
    id: "implementer",
    handle: "implementer",
    // Writes, so the ceiling is ask: every non-read tool waits for approval.
    document: {
      icon: "bot", color: "neutral", authority: "write_workspace", permissionCeiling: "ask",
      allowedTools: ["read", "ls", "grep", "find", "write", "edit", "exec", "bash"],
    },
  },
];

/**
 * Build the draft a template produces. A draft, not a saved Hero: nothing is
 * POSTed until the author presses Create, so a template can never leave a
 * half-configured Hero behind.
 */
export function heroFromTemplate(template: HeroTemplate, modelRef: string, copy: {
  name: string; description: string; prompt: string;
}): HeroDocument {
  return {
    ...defaultHero(template.handle, copy.name, modelRef),
    ...template.document,
    // Copied, not referenced: the template list is module-level and must not be
    // mutated by an edit that later lands on the document.
    allowedTools: [...template.document.allowedTools],
    description: copy.description,
    prompt: copy.prompt,
  };
}
