"use client";

import { defaultHero, slugifyHandle, type HeroDocument } from "./hero-model";

/**
 * Save-as-draft handoff for temporary (inline) Heroes. A delegated child's
 * completion card offers "save as Hero draft"; the draft opens UNSAVED in the
 * Heroes editor and the author still presses Create — promotion from temporary
 * to permanent is a user action, never an automatic publish.
 *
 * The slot is module-level because the offer comes from the conversation
 * (ChildRunRow) and the consumer is the Heroes editor, which may mount later
 * (settings opens on another tab first) or already be mounted.
 */
export interface InlineTaskSpec {
  prompt: string;
  model?: string;
  allowedTools?: string[];
  write?: boolean;
}

let pending: HeroDocument | null = null;
const listeners = new Set<(draft: HeroDocument) => void>();

export function offerHeroDraft(draft: HeroDocument) {
  pending = draft;
  for (const listener of listeners) listener(draft);
}

export function consumeHeroDraft(): HeroDocument | null {
  const draft = pending;
  pending = null;
  return draft;
}

export function onHeroDraftOffered(listener: (draft: HeroDocument) => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

/** inlineTasksFromArguments reads the inline specs of a delegate_tasks call,
 * keyed by task name, so a child completion card can find the spec it ran. */
export function inlineTasksFromArguments(args: unknown): Record<string, InlineTaskSpec> {
  const result: Record<string, InlineTaskSpec> = {};
  if (!args || typeof args !== "object") return result;
  const tasks = (args as Record<string, unknown>).tasks;
  if (!Array.isArray(tasks)) return result;
  for (const entry of tasks) {
    if (!entry || typeof entry !== "object") continue;
    const task = entry as Record<string, unknown>;
    const inline = task.inline;
    if (!inline || typeof inline !== "object" || typeof task.name !== "string") continue;
    const spec = inline as Record<string, unknown>;
    if (typeof spec.prompt !== "string") continue;
    result[task.name] = {
      prompt: spec.prompt,
      model: typeof spec.model === "string" ? spec.model : undefined,
      allowedTools: Array.isArray(spec.allowedTools) ? spec.allowedTools.map(String) : undefined,
      write: spec.write === true,
    };
  }
  return result;
}

/** heroDraftFromInline seeds the editor's unsaved draft from one inline spec.
 * An empty model ref is filled by the editor with the default model on open. */
export function heroDraftFromInline(taskName: string, spec: InlineTaskSpec): HeroDocument {
  const seed = defaultHero(slugifyHandle(taskName), taskName, spec.model ?? "");
  seed.prompt = spec.prompt;
  seed.allowedTools = spec.allowedTools?.length ? [...spec.allowedTools] : ["read", "ls", "grep", "find"];
  if (spec.write) {
    seed.authority = "write_workspace";
    seed.permissionCeiling = "ask";
  }
  return seed;
}