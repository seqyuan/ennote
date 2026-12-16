import { expect, test, type Page, type Route } from "@playwright/test";
import { selectProject, tryFulfillHarnessRoutes } from "./harness";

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
  "Skills", "Skill", "MCP", "Session",
  "Sessions", "Task", "Tasks", "Agent", "Worker", "Ennote", "Pack", "Packs",
  "Builder", "Claude", "Code", "Codex", "Cursor", "pi", "PubMed", "Tauri",
  // Field and format names that are also what the reader types.
  "Slug", "Handle", "ID", "JSON", "API", "URL", "tokens", "token", "Agent",
  // Values a mocked Worker returns rather than copy.
  "Provider", "global", "project", "user", "builtin", "local", "active", "English",
  "Configured", "openai", "compatible", "gpt", "Main",
  // Worker API tool identifiers (KNOWN_TOOL_NAMES, lib/policy-config.ts): the
  // tool-policy chips render them verbatim because they are what the API
  // accepts, not UI copy. "edit" collides with the UI vocabulary. KEPT is
  // case-sensitive, so this keeps exactly the lowercase chip spelling. The
  // phrase regex has no underscore in its word class, so a run can stop
  // mid-identifier ("edit, publish" out of "edit, publish_artifact"); keeping
  // "edit" drops that run to one meaningful word, under the two-word phrase
  // threshold. The single-word split below keeps underscores, so
  // publish_artifact is never broken into the UI word "publish".
  "edit",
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
  // names and identifiers in the middle of a Chinese sentence do not. The
  // split keeps underscores inside a word so a snake_case identifier
  // (publish_artifact) is not broken into UI words ("publish").
  for (const word of text.split(/[^A-Za-z_-]+/)) {
    if (word.length >= 3 && UI_WORDS.has(word.toLowerCase()) && !KEPT.has(word)) found.add(word);
  }

  return [...found];
}

/** Every tab of the settings page, by its Chinese label. */
const TABS = ["通用", "模型", "策略", "上下文与会话", "模板", "MCP", "技能", "资源包"];

async function openSettings(page: Page) {
  await page.getByRole("button", { name: "设置", exact: true }).click();
  await expect(page.getByRole("region", { name: "设置" })).toBeVisible();
}

test("the settings page has no English left in the Chinese UI", async ({ page }) => {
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

  const settingsPage = page.getByRole("region", { name: "设置" });
  const leftovers: string[] = [];

  for (const tab of TABS) {
    await settingsPage.getByRole("tab", { name: tab, exact: true }).click();
    // The panel settles after its own fetch; read the text once it has rendered.
    await expect(settingsPage.getByRole("tabpanel")).toBeVisible();
    await page.waitForTimeout(150);
    const text = await settingsPage.getByRole("tabpanel").innerText();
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

test("the Heroes and Graphs pages have no English left in the Chinese UI", async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem("ennote-locale", "zh-CN"));
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.route("**/api/worker/v1/**", async (route: Route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    // Both pages are read in their empty state: that is where the copy lives
    // (welcome card, catalog placeholder, detail placeholder).
    return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ data: [] }) });
  });

  const leftovers: string[] = [];
  for (const [route, heading] of [["/heroes", "英雄"], ["/graphs", "图谱"]] as const) {
    await page.goto(route);
    await expect(page.getByRole("heading", { level: 1, name: heading, exact: true })).toBeVisible();
    await page.waitForTimeout(400);
    const words = englishLeft(await page.locator("body").innerText());
    if (words.length > 0) leftovers.push(`${route}: ${words.join(", ")}`);
  }

  expect(leftovers).toEqual([]);
});

test("a restored chat turn has no English left in the Chinese UI", async ({ page }) => {
  await page.addInitScript(() => window.localStorage.setItem("ennote-locale", "zh-CN"));
  await page.setViewportSize({ width: 1280, height: 900 });

  // The mock shape is session-history.spec.ts's, which is known to render a
  // transcript: a spec that guesses these shapes crashes the shell instead of
  // reading it.
  const now = "2026-07-28T00:00:00Z";
  const project = { id: "zh-project", name: "中文项目", description: "", status: "active", createdAt: now, updatedAt: now };
  const session = {
    id: "zh-session", projectId: project.id, title: "中文会话", status: "active", mode: "hosted",
    activeLeafMessageId: "m2", createdAt: now, updatedAt: now,
  };
  const message = (id: string, parent: string | undefined, role: "user" | "assistant", text: string) => ({
    id, sessionId: session.id, parentMessageId: parent, role, status: "complete",
    speakerKind: role === "user" ? "user" : "host",
    speakerSnapshot: role === "user" ? { kind: "user", displayName: "你" } : { kind: "host", displayName: "主理人" },
    addresseeKind: role === "user" ? "host" : undefined,
    visibility: "public",
    parts: [{ type: "text", text }],
    createdAt: now,
  });

  await page.route("**/api/worker/v1/**", async (route: Route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    const data: Record<string, unknown> = {
      "/v1/projects": [project],
      [`/v1/projects/${project.id}/sessions`]: [session],
      [`/v1/sessions/${session.id}`]: session,
      [`/v1/sessions/${session.id}/active-run`]: null,
      [`/v1/sessions/${session.id}/compactions`]: [],
      [`/v1/sessions/${session.id}/messages`]: {
        messages: [message("m1", undefined, "user", "你好"), message("m2", "m1", "assistant", "这是回答。")],
        hasMore: false, activeLeafMessageId: "m2",
      },
    };
    if (path in data) {
      return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ data: data[path] }) });
    }
    return route.fulfill({ status: 404, contentType: "application/json", body: JSON.stringify({ error: { message: path } }) });
  });

  await page.goto("/");
  await selectProject(page, project.name);
  await page.getByText(session.title, { exact: true }).click();
  await expect(page.getByText("这是回答。", { exact: true })).toBeVisible();

  expect(englishLeft(await page.locator("body").innerText())).toEqual([]);
});
