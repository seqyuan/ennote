import { expect, test, type Page, type Route } from "@playwright/test";
import { tryFulfillHarnessRoutes } from "./harness";

/**
 * The Chinese UI renders from the dictionary — everywhere.
 *
 * The other guards are static: one counts copy that bypasses `t()`, another asks
 * whether the keys a component requests exist. Neither can see a string that was
 * translated *wrongly* (an English value left on the Chinese side), nor a panel
 * that renders from data in English. This spec reads what is actually on screen
 * and fails on any Latin word the Chinese copy does not deliberately keep.
 */

/**
 * Words the Chinese copy keeps on purpose: product names, protocol names, and
 * the identifiers a reader types back into the product. Everything else has a
 * Chinese rendering, so its appearance is a missed translation.
 */
const KEPT = new Set([
  // Products and protocols.
  "Skills", "Skill", "Graph", "Graphs", "Hero", "Heroes", "MCP", "Session",
  "Sessions", "Task", "Tasks", "Agent", "Worker", "Ennote", "Pack", "Packs",
  "Builder", "Claude", "Code", "Codex", "Cursor", "pi", "PubMed", "Tauri",
  // Field and format names that are also what the reader types.
  "Slug", "Handle", "ID", "JSON", "API", "URL", "tokens", "token", "Agent",
  // Values a mocked Worker returns rather than copy.
  "Provider", "global", "project", "user", "builtin", "local", "active", "English",
  "Configured", "openai", "compatible", "gpt", "Main", "Host",
]);

/**
 * Words that belong to the UI vocabulary rather than to a path or a product name.
 * A single one of these in a Chinese panel is a missed translation; a single
 * "markdown" or "prompts" is a file name inside a sentence and is not.
 */
const UI_WORDS = new Set([
  "add", "advanced", "apply", "approve", "available", "body", "cancel", "check",
  "close", "copy", "create", "default", "delete", "description", "details",
  "disabled", "discard", "download", "draft", "edit", "enabled", "expand",
  "filter", "install", "installed", "loading", "mode", "name", "new", "open",
  "override", "preview", "publish", "published", "refresh", "reject", "remove",
  "rename", "retry", "revoke", "save", "saved", "search", "select", "settings",
  "system", "template", "unsaved", "update", "view", "light", "dark",
]);

/** English left on screen: a Latin phrase, or a single UI word. */
function englishLeft(text: string): string[] {
  const found = new Set<string>();

  // Two or more Latin words separated by spaces or commas is a phrase, which no
  // Chinese sentence carries unless something was not translated. Dots and
  // slashes are excluded on purpose: those join a path, not words.
  for (const run of text.match(/[A-Za-z][A-Za-z-]*(?:[ ,·]+[A-Za-z][A-Za-z-]*)+/g) ?? []) {
    const meaningful = run
      .split(/[^A-Za-z-]+/)
      .filter(word => word.length >= 3 && !KEPT.has(word) && word !== word.toUpperCase());
    if (meaningful.length >= 2) found.add(run.trim());
  }

  // A single word is copy only if it belongs to the UI vocabulary; paths, file
  // names and identifiers in the middle of a Chinese sentence do not.
  for (const word of text.split(/[^A-Za-z-]+/)) {
    if (word.length >= 3 && UI_WORDS.has(word.toLowerCase()) && !KEPT.has(word)) found.add(word);
  }

  return [...found];
}

/** Every tab of the settings dialog, by its Chinese label. */
const TABS = ["通用", "模型", "策略", "上下文与会话", "模板", "MCP", "技能", "资源包"];

async function openSettings(page: Page) {
  await page.getByRole("button", { name: "设置", exact: true }).click();
  await expect(page.getByRole("dialog", { name: "设置" })).toBeVisible();
}

test("the settings dialog has no English left in the Chinese UI", async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem("ennote-locale", "zh-CN"));
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.route("**/api/worker/v1/**", async (route: Route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    // Empty shapes, not empty lists everywhere: a board reading `.templates.length`
    // off `[]` crashes, and a crashed panel is not the text this spec means to read.
    const empty: Record<string, unknown> = {
      "/v1/projects": [],
      "/v1/prompt-templates": { templates: [], diagnostics: [], globalTemplates: [], globalRecoveryMode: false },
      "/v1/skills": { skills: [], diagnostics: [], projectResourcesLoaded: false },
      "/v1/skills/roots": { items: [] },
      "/v1/packs": [],
      "/v1/graphs": [],
      "/v1/provider-profiles": [],
      "/v1/model-profiles": [],
      "/v1/policy-profiles": [],
    };
    if (path in empty) {
      return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ data: empty[path] }) });
    }
    if (route.request().method() === "GET") {
      return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ data: [] }) });
    }
    return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ data: {} }) });
  });

  await page.goto("/");
  await openSettings(page);

  const dialog = page.getByRole("dialog", { name: "设置" });
  const leftovers: string[] = [];

  for (const tab of TABS) {
    await dialog.getByRole("tab", { name: tab, exact: true }).click();
    // The panel settles after its own fetch; read the text once it has rendered.
    await expect(dialog.getByRole("tabpanel")).toBeVisible();
    await page.waitForTimeout(150);
    const text = await dialog.getByRole("tabpanel").innerText();
    const words = englishLeft(text);
    if (words.length > 0) leftovers.push(`${tab}: ${words.join(", ")}`);
  }

  expect(leftovers).toEqual([]);
});

test("the workspace chrome has no English left in the Chinese UI", async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem("ennote-locale", "zh-CN"));
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.route("**/api/worker/v1/**", async (route: Route) => {
    if (await tryFulfillHarnessRoutes(route)) return;
    return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ data: [] }) });
  });

  await page.goto("/");
  await expect(page.getByRole("button", { name: "设置", exact: true })).toBeVisible();

  const shell = await page.locator("body").innerText();
  expect(englishLeft(shell)).toEqual([]);
});
