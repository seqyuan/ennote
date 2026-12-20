#!/usr/bin/env node
/**
 * Hardcoded-copy guard.
 *
 * A user-visible English string written straight into JSX is invisible to every
 * other check this repository has: `tsc` is happy, the messages-parity test only
 * compares dictionaries to each other, and the i18n coverage test only asks
 * whether the keys a component *does* request exist. The result is a translated
 * shell around panels that still answer in English.
 *
 * The rule: user-visible copy comes from `t("…")`. This guard counts the strings
 * that do not, per file, against a recorded ceiling — the same ratchet shape
 * `scripts/check-file-sizes.mjs` uses, so the number can only go down. Migrating
 * a panel means wrapping its strings and lowering its ceiling in
 * `scripts/hardcoded-copy-allowlist.json`; a file that reaches zero drops out of
 * the list.
 *
 * The list is now empty, so the ratchet has become a prohibition: any counted
 * string fails lint. An entry is still honoured if a panel ever has to land copy
 * ahead of its translations, but the reason belongs in the file that adds it.
 *
 * Usage:
 *   node scripts/check-hardcoded-copy.mjs           # check (fails over a ceiling)
 *   node scripts/check-hardcoded-copy.mjs --list    # print what it counts
 */
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";

const ALLOWLIST_PATH = "scripts/hardcoded-copy-allowlist.json";
const SCAN_ROOTS = [
  { dir: "components", ext: ".tsx" },
  { dir: "components", ext: ".ts" },
  { dir: "app", ext: ".tsx" },
  { dir: "hooks", ext: ".ts" },
  { dir: "lib", ext: ".ts" },
];

/** Names that are product names, not words to translate. Hero/Graph are not
 * here: the UI translates them (英雄/图谱), so the guard must catch them.
 * Transport protocol names stay verbatim in every locale, like MCP/JSON/API. */
const PROPER_NOUNS = new Set([
  "Skills", "Chat", "MCP", "Task", "Tasks",
  "Packs", "Builder", "Claude Code", "Codex", "Cursor", "pi", "Ennote", "PubMed", "Session",
  "Sessions", "Project", "Projects", "Run", "Runs", "Worker", "API", "JSON",
  "Streamable HTTP", "HTTP + SSE",
]);

/** A JSX text node: `>` + copy + the next tag or expression. Spans lines, and
 * the lookbehind keeps `=>` arrows out. The class includes `…` so a loading
 * label ("Loading Graph…") is copy, not a gap the ellipsis slips through. */
const TEXT_NODE = /(?<!=)>\s*([A-Za-z][a-zA-Z0-9 ',.:;!?()—–…-]{2,}?)\s*(?=[<{])/g;
/** A quote-valued attribute that a reader hears or sees. */
const ATTRIBUTE = /(?:aria-label|title|placeholder|alt)="([A-Z][^"]{2,})"/g;
/** Confirm-dialog options are copy even though they are object properties. */
const CONFIRM_OPTION = /(?:title|description|confirmLabel|cancelLabel):\s*(?:"([A-Z][^"]{2,})"|`([A-Z][^`]{2,})`)/g;
/** Prose string literals in hooks/lib and components: toasts, error sentences,
 * labels, and the ternary branches of a button ("Publishing…" : "Publish"). */
const TS_LITERAL = /"([A-Z][^"\\]{3,})"/g;

/** Lines that look like code rather than copy: type members, signatures, generics. */
function isCodeLine(line) {
  if (/^\s*(?:\/\/|\*|\/\*)/.test(line)) return true;
  if (/\bPromise\s*</.test(line)) return true;
  if (/=>\s*(?:void|Promise)/.test(line)) return true;
  if (/^\s*[a-zA-Z]+:\s*\(/.test(line)) return true;
  if (/<[A-Z][a-zA-Z]*\s*\/?>/.test(line) === false && /:\s*[A-Z]/.test(line)) return false;
  return false;
}

function looksLikeCopy(text) {
  if (PROPER_NOUNS.has(text.trim())) return false;
  if (!/[a-z]/.test(text)) return false;
  const trimmed = text.trim();
  // SVG path data ("M1 4.5A1 1 0 0 1 …") is geometry, not copy. It starts with a
  // moveto command followed by a coordinate, which no reader-facing sentence does.
  if (/^[Mm]\d/.test(trimmed)) return false;
  // One word is copy when it is capitalised and a word ("Open", "Close"); it is
  // data when it looks like a path or an identifier. A lowercase single word
  // after `>` is a variable in a comparison, not a text node.
  if (!trimmed.includes(" ") && /[/._:0-9]/.test(trimmed)) return false;
  if (/^[a-z]/.test(trimmed) && !trimmed.includes(" ")) return false;
  return true;
}

function walk(dir, ext, out = []) {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) {
      if (name === "node_modules" || name === "__snapshots__" || name === "locales") continue;
      walk(path, ext, out);
    } else if (name.endsWith(ext) && !name.endsWith(".gen.ts") && !name.endsWith(".test.ts")) {
      out.push(path);
    }
  }
  return out;
}

function countFile(path) {
  const content = readFileSync(path, "utf8");
  const lines = content.split("\n");
  const lineAt = (index) => content.slice(0, index).split("\n").length;
  // Static-export metadata is build-time English (no per-locale generateMetadata
  // with output: "export"), and `prompt:` values are model instructions, not
  // reader-facing copy. Neither belongs to the t() surface.
  const exempt = new Set();
  let inMetadata = false;
  let inJsxComment = false;
  lines.forEach((line, index) => {
    if (/export const metadata\b/.test(line)) inMetadata = true;
    if (inMetadata) {
      exempt.add(index + 1);
      if (/^};/.test(line)) inMetadata = false;
    }
    if (/\bprompt:\s*"/.test(line)) exempt.add(index + 1);
    // A JSX comment {/* … */} can span lines whose continuation does not start
    // with `*`, so isCodeLine misses them. Track the block and exempt it: comment
    // prose is never reader-facing copy. The opener is `{/*`, which no string
    // literal in the scanned sources contains (a `text/*` accept pattern is not it).
    if (inJsxComment) {
      exempt.add(index + 1);
      if (line.includes("*/}")) inJsxComment = false;
    } else if (line.includes("{/*")) {
      exempt.add(index + 1);
      if (!line.includes("*/}")) inJsxComment = true;
    }
  });
  const skipped = (lineNumber) => {
    if (exempt.has(lineNumber)) return true;
    const line = lines[lineNumber - 1] ?? "";
    return /t\(\s*"/.test(line) || isCodeLine(line);
  };
  const hits = [];
  const seen = new Set();
  const record = (line, kind, copy) => {
    const key = `${line}:${copy}`;
    if (seen.has(key)) return;
    seen.add(key);
    hits.push({ line, kind, copy });
  };
  for (const match of content.matchAll(TEXT_NODE)) {
    const line = lineAt(match.index + match[0].indexOf(match[1]));
    if (skipped(line)) continue;
    if (looksLikeCopy(match[1])) record(line, "text", match[1]);
  }
  lines.forEach((line, index) => {
    if (skipped(index + 1)) return;
    for (const match of line.matchAll(ATTRIBUTE)) {
      if (looksLikeCopy(match[1])) record(index + 1, "attr", match[1]);
    }
    for (const match of line.matchAll(CONFIRM_OPTION)) {
      const copy = match[1] ?? match[2];
      if (looksLikeCopy(copy)) record(index + 1, "confirm", copy);
    }
    if (path.endsWith(".ts") || path.endsWith(".tsx")) {
      for (const match of line.matchAll(TS_LITERAL)) {
        const copy = match[1].trim();
        // Single-word literals are usually state values or identifiers; prose
        // (a space or a sentence ending) is what a reader sees.
        if (!/\s/.test(copy) && !/[.!?…]$/.test(copy)) continue;
        // A literal compared against (`=== "Not found"`, `case "Ready"`) is
        // logic, not copy: wrapping it in t() would silently compare against the
        // translated value. Leave comparison operands alone.
        const before = line.slice(0, match.index);
        if (/(?:===|!==|==|!=)\s*$/.test(before) || /\bcase\s+$/.test(before)) continue;
        if (looksLikeCopy(match[1])) record(index + 1, "literal", match[1]);
      }
    }
  });
  return hits;
}

function main() {
  const listOnly = process.argv.includes("--list");
  const allowlist = JSON.parse(readFileSync(ALLOWLIST_PATH, "utf8"));
  const found = new Map();
  for (const { dir, ext } of SCAN_ROOTS) {
    for (const file of walk(dir, ext)) {
      const hits = countFile(file);
      if (hits.length > 0) found.set(file, hits);
    }
  }

  if (listOnly) {
    for (const [file, hits] of [...found].sort((a, b) => b[1].length - a[1].length)) {
      console.log(`\n${file}  (${hits.length}, ceiling ${allowlist[file] ?? 0})`);
      for (const hit of hits) console.log(`  ${hit.line}  ${hit.kind}  ${hit.copy}`);
    }
    return 0;
  }

  const problems = [];
  for (const [file, hits] of found) {
    const ceiling = allowlist[file] ?? 0;
    if (hits.length > ceiling) {
      problems.push(`${file}: ${hits.length} hardcoded strings, ceiling ${ceiling}`);
      for (const hit of hits.slice(0, 5)) problems.push(`    ${hit.line}  ${hit.copy}`);
    }
  }
  for (const file of Object.keys(allowlist)) {
    if (!found.has(file)) {
      problems.push(`${file}: recorded ceiling ${allowlist[file]} but no hardcoded copy left — delete the entry`);
    } else if (found.get(file).length < allowlist[file]) {
      problems.push(`${file}: ${found.get(file).length} left, ceiling still ${allowlist[file]} — lower it to ${found.get(file).length}`);
    }
  }

  if (problems.length > 0) {
    console.error("Hardcoded copy guard failed:\n");
    for (const line of problems) console.error("  - " + line);
    console.error("\nWrap the copy in t(\"namespace.key\"), add the key to both locales, then lower the ceiling.");
    return 1;
  }

  const files = [...found].filter(([file]) => allowlist[file] !== undefined);
  const total = files.reduce((sum, [, hits]) => sum + hits.length, 0);
  console.log(`Hardcoded copy guard passed (${files.length} files, ${total} recorded strings).`);
  return 0;
}

process.exit(main());
