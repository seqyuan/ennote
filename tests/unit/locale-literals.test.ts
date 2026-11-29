import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";

import { describe, expect, it } from "vitest";

// Locale copy is written as literals, not \uXXXX escapes: a terminology sweep
// must stay readable in the diff, and a mixed file hides half its strings.
function localeFiles(): string[] {
  const files: string[] = [];
  const walk = (dir: string) => {
    for (const name of readdirSync(dir)) {
      const path = join(dir, name);
      if (statSync(path).isDirectory()) walk(path);
      else if (name.endsWith(".ts")) files.push(path);
    }
  };
  walk("lib/locales");
  return files;
}

describe("locale literals", () => {
  it("has no \\uXXXX escapes in locale sources", () => {
    const escaped: string[] = [];
    for (const file of localeFiles()) {
      if (/\\u[0-9a-fA-F]{4}/.test(readFileSync(file, "utf8"))) escaped.push(file);
    }
    expect(escaped).toEqual([]);
  });
});