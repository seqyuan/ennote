import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";

import { describe, expect, it } from "vitest";

import { messages, placeholders } from "@/lib/messages";

/**
 * Every `t("…")` key the UI asks for has to exist.
 *
 * `translate` falls back to the key, so a typo does not throw — it ships as the
 * literal `settings.mcp.test` in the middle of a button. The parity test cannot
 * see that: it compares the two dictionaries to each other, and both would be
 * missing the same key.
 */
function sources(): string[] {
  const files: string[] = [];
  const walk = (dir: string) => {
    for (const name of readdirSync(dir)) {
      const path = join(dir, name);
      if (statSync(path).isDirectory()) {
        walk(path);
      } else if (name.endsWith(".tsx") || name.endsWith(".ts")) {
        files.push(path);
      }
    }
  };
  walk("components");
  for (const name of readdirSync("hooks")) {
    if (name.endsWith(".ts")) files.push(join("hooks", name));
  }
  return files;
}

describe("copy coverage", () => {
  it("asks only for keys the dictionary has", () => {
    const known = new Set(Object.keys(messages.en));
    const missing: string[] = [];

    for (const file of sources()) {
      const source = readFileSync(file, "utf8");
      for (const match of source.matchAll(/\bt\(\s*["'`]([a-zA-Z][a-zA-Z0-9_.]*)["'`]/g)) {
        const key = match[1];
        // Template-built keys arrive as a prefix; the family test below covers them.
        if (key.endsWith(".") || !key.includes(".")) continue;
        if (!known.has(key)) missing.push(`${file}: ${key}`);
      }
    }

    expect(missing).toEqual([]);
  });

  it("covers the template-built key families", () => {
    for (const key of [
      "settings.graph.view.tasks",
      "settings.graph.view.graph",
      "settings.graph.view.build",
    ]) {
      expect(Object.keys(messages.en)).toContain(key);
      expect(Object.keys(messages["zh-CN"])).toContain(key);
    }
  });

  it("keeps the two dictionaries placeholder-compatible", () => {
    for (const [key, english] of Object.entries(messages.en)) {
      expect(placeholders(messages["zh-CN"][key]), `zh-CN:${key}`).toEqual(placeholders(english));
    }
  });
});
