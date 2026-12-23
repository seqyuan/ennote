import { expect, test, type Page, type Route } from "@playwright/test";
import { tryFulfillHarnessRoutes } from "./harness";

const now = "2026-08-08T00:00:00Z";
const provider = { id: "provider", name: "anthropic", providerType: "openai-compatible", baseUrl: "https://example.test", apiKey: "test", status: "active", createdAt: now, updatedAt: now };
const model = { id: "model-role", providerId: provider.id, modelName: "role-model", displayName: "Role Model", contextWindow: 32000, maxOutputTokens: 2048, supportsVision: false, supportsToolUse: true, supportsThinking: true, thinkingDialect: "openai_reasoning_effort", supportedThinkingEfforts: ["default", "medium"], isDefault: true, status: "active", createdAt: now, updatedAt: now };

function documentFixture() {
  return {
    schemaVersion: 1, handle: "security-reviewer", name: "Security Reviewer", description: "Independent review", positioning: "Use after trust-boundary changes.", icon: "shield-check", color: "neutral",
    // providerId/modelName of the mocked model profile, so the editor can save.
    model: { ref: "provider/role-model", thinkingEffort: "medium", fallbacks: [] }, skills: [{ id: "global/web-search", mode: "available" }],
    authority: "read_only", permissionCeiling: "discuss", allowedTools: ["read", "grep"],
    context: { defaultMode: "room", allowedModes: ["room", "fresh"] },
    delegation: { admission: "approval_required", allowedCallerKinds: ["host"], allowedStrategies: ["single"], maxInvocationsPerParentRun: 1, maxConcurrentInstances: 1, budgetCeiling: { maxModelCalls: 4, maxToolCalls: 8, maxTotalTokens: 20000, maxOutputTokens: 4000, maxCostUsdMicros: 100000, maxWallTimeMs: 120000 } },
    outputContract: "text-v1", maxLoopIterations: 8, prompt: "Review evidence independently.",
  };
}

function fulfill(route: Route, data: unknown, status = 200) {
  return route.fulfill({ status, contentType: "application/json", body: JSON.stringify({ data }) });
}

async function mockHeroes(page: Page, onPatch?: (body: Record<string, unknown>) => void, onPublish?: () => void, initialDocument?: ReturnType<typeof documentFixture>) {
  let digest = "sha256:" + "a".repeat(64);
  let document = initialDocument ?? documentFixture();
  let delegationState = { heroId: "security-reviewer", enabled: true, epoch: 0, activeDelegationItems: 0 };
  await page.route("**/api/worker/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    const method = route.request().method();
    if (path === "/v1/projects") return fulfill(route, []);
    if (path === "/v1/provider-profiles") return fulfill(route, [provider]);
    if (path === "/v1/model-profiles") return fulfill(route, [model]);
    if (path === "/v1/policy-profiles") return fulfill(route, []);
    if (path === "/v1/global-heroes" && method === "GET") return fulfill(route, [{ id: "security-reviewer", name: "Security Reviewer", path: "/home/heroes/security-reviewer/hero.md", digest }]);
    if (path === "/v1/global-heroes/security-reviewer" && method === "GET") return fulfill(route, { id: "security-reviewer", name: document.name, path: "/home/heroes/security-reviewer/hero.md", digest, document });
    if (path === "/v1/global-heroes/security-reviewer" && method === "PATCH") {
      const body = JSON.parse(route.request().postData() ?? "{}");
      onPatch?.(body);
      document = body.document;
      digest = "sha256:" + "b".repeat(64);
      return fulfill(route, { id: "security-reviewer", name: document.name, path: "/home/heroes/security-reviewer/hero.md", digest, document });
    }
    if (path === "/v1/global-heroes/security-reviewer/versions" && method === "GET") {
      return fulfill(route, [{ schemaVersion: 1, resourceId: "security-reviewer", version: 1, digest: "sha256:" + "c".repeat(64), publishedAt: now }]);
    }
    if (path === "/v1/global-heroes/security-reviewer/versions/v000001/source" && method === "GET") {
      return fulfill(route, { handle: "security-reviewer", revisionId: "v000001", digest: "sha256:" + "c".repeat(64),
        filename: "hero.md", source: "---\nhandle: security-reviewer\n---\nReview evidence independently.\n" });
    }
    if (path === "/v1/global-heroes/security-reviewer/delegation") {
      if (method === "GET") return fulfill(route, delegationState);
      if (method === "POST") {
        const body = JSON.parse(route.request().postData() ?? "{}");
        if (typeof body.enabled === "boolean" && delegationState.enabled !== body.enabled) {
          delegationState = { ...delegationState, enabled: body.enabled, epoch: delegationState.epoch + 1 };
        }
        return fulfill(route, delegationState);
      }
    }
    if (path === "/v1/global-heroes/security-reviewer/publish") {
      onPublish?.();
      return fulfill(route, { role: { id: "runtime-role" }, version: { id: "role-v1", version: 1 } }, 201);
    }
    return route.abort();
  });
}

test("global file Role auto-saves structured fields and publishes explicitly", async ({ page }) => {
  let patch: Record<string, unknown> | undefined;
  let published = false;
  await mockHeroes(page, (body) => { patch = body; }, () => { published = true; });
  await page.goto("/heroes");
  await expect(page.getByRole("option", { name: /Security Reviewer/ })).toBeVisible();
  await page.getByLabel("Description").fill("Independent security and privacy review");
  await page.getByLabel("Description").blur();
  await expect.poll(() => patch).toBeTruthy();
  expect(patch?.expectedDigest).toBe("sha256:" + "a".repeat(64));
  expect((patch?.document as { description: string }).description).toBe("Independent security and privacy review");
  expect(published).toBe(false);
  await page.getByRole("button", { name: "Publish", exact: true }).click();
  await expect.poll(() => published).toBe(true);
});

test("global file Role authors the context modes delegation and reply need", async ({ page }) => {
  const patches: Array<Record<string, unknown>> = [];
  await mockHeroes(page, (body) => { patches.push(body); });
  await page.goto("/heroes");
  await expect(page.getByRole("option", { name: /Security Reviewer/ })).toBeVisible();
  // The default-mode select was removed: the default is derived (first allowed
  // mode in canonical order) and marked with a badge on that mode. Room is first
  // in the fixture, so the badge is present and there is no select to assert.
  await expect(page.getByLabel("Default context mode")).toHaveCount(0);
  await expect(page.getByText("Default", { exact: true })).toBeVisible();
  // task_only is what lets the Hero run as a delegated child; without a UI
  // control for it a Hero created here could never be delegated to.
  await page.getByRole("checkbox", { name: "Task only" }).check();
  await expect.poll(() => patches.length).toBeGreaterThan(0);
  const document = patches.at(-1)?.document as { context: { allowedModes: string[]; defaultMode: string } };
  expect(document.context.allowedModes).toContain("task_only");
  // The derived default is written back, not just badged on screen.
  expect(document.context.defaultMode).toBe("room");
  await page.getByRole("checkbox", { name: "Reply" }).check();
  await expect.poll(() => patches.length).toBeGreaterThan(1);
  const replied = patches.at(-1)?.document as { context: { allowedModes: string[] } };
  expect(replied.context.allowedModes).toEqual(expect.arrayContaining(["reply", "task_only"]));
});

test("opening a Hero with a legacy default mode normalises it to the canonical first mode", async ({ page }) => {
  const patches: Array<Record<string, unknown>> = [];
  const legacy = documentFixture();
  // The old free dropdown could persist any allowed mode as the default; the
  // derived-default UI must not badge Room while the file still says task_only.
  legacy.context = { defaultMode: "task_only", allowedModes: ["room", "fresh", "task_only"] };
  await mockHeroes(page, (body) => { patches.push(body); }, undefined, legacy);
  await page.goto("/heroes");
  await expect(page.getByRole("option", { name: /Security Reviewer/ })).toBeVisible();
  await expect.poll(() => patches.length).toBe(1);
  const document = patches[0].document as { context: { defaultMode: string } };
  expect(document.context.defaultMode).toBe("room");
  // The badge sits on Room, matching what was persisted.
  await expect(page.locator(".global-hero-mode-wrap", { has: page.getByRole("checkbox", { name: "Room" }) }).getByText("Default", { exact: true })).toBeVisible();
});

test("creating a Hero opens a draft, derives the handle from the name, and POSTs on Create", async ({ page }) => {
  let created: Record<string, unknown> | undefined;
  const digest = "sha256:" + "c".repeat(64);
  await page.route("**/api/worker/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    const method = route.request().method();
    if (path === "/v1/projects") return fulfill(route, []);
    if (path === "/v1/provider-profiles") return fulfill(route, [provider]);
    if (path === "/v1/model-profiles") return fulfill(route, [model]);
    if (path === "/v1/policy-profiles") return fulfill(route, []);
    if (path === "/v1/skills") return fulfill(route, { skills: [], diagnostics: [] });
    if (path === "/v1/global-heroes" && method === "GET") {
      return fulfill(route, created ? [{ id: "report-writer", name: "Report Writer", path: "/home/heroes/report-writer/hero.md", digest }] : []);
    }
    if (path === "/v1/global-heroes" && method === "POST") {
      const body = JSON.parse(route.request().postData() ?? "{}");
      const doc = body.document as Record<string, unknown>;
      created = doc;
      return fulfill(route, { id: doc.handle, name: doc.name, path: `/home/heroes/${doc.handle}/hero.md`, digest, document: doc }, 201);
    }
    return route.abort();
  });
  await page.goto("/heroes");
  // The inline id/name strip is gone: an empty catalog offers only the Add button.
  await expect(page.getByText("No global Heroes")).toBeVisible();
  await page.getByRole("button", { name: "Add Hero" }).click();
  // Add opens the starting point, not an empty form: a template is a choice the
  // author makes, and a blank draft is one of the rows.
  await page.getByRole("button", { name: "Create from blank" }).click();
  // Fail loudly here if the draft never opened (e.g. models had not landed yet).
  await expect(page.getByRole("button", { name: "Create", exact: true })).toBeDisabled();
  // The draft opens in the detail pane; the handle is derived from the name.
  await page.getByLabel("Name", { exact: true }).fill("Report Writer");
  await expect(page.getByLabel("Handle", { exact: true })).toHaveValue("report-writer");
  // Draft edits stay local: toggling a context mode issues no POST or PATCH.
  await page.getByRole("checkbox", { name: "Task only" }).uncheck();
  await expect(page.getByRole("checkbox", { name: "Task only" })).not.toBeChecked();
  expect(created).toBeUndefined();
  // A hand-typed invalid handle disables Create and explains why inline.
  await page.getByLabel("Handle", { exact: true }).fill("Bad Handle");
  await expect(page.getByRole("button", { name: "Create", exact: true })).toBeDisabled();
  await expect(page.getByText("A name and a valid handle", { exact: false })).toBeVisible();
  expect(created).toBeUndefined();
  await page.getByLabel("Handle", { exact: true }).fill("report-writer");
  await page.getByRole("button", { name: "Create", exact: true }).click();
  await expect.poll(() => created).toBeTruthy();
  expect((created as { handle: string }).handle).toBe("report-writer");
  expect((created as { name: string }).name).toBe("Report Writer");
});

test("a template seeds a draft with its tools and prompt, and says where they came from", async ({ page }) => {
  let created: Record<string, unknown> | undefined;
  const digest = "sha256:" + "e".repeat(64);
  await page.route("**/api/worker/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    const method = route.request().method();
    if (path === "/v1/projects") return fulfill(route, []);
    if (path === "/v1/provider-profiles") return fulfill(route, [provider]);
    if (path === "/v1/model-profiles") return fulfill(route, [model]);
    if (path === "/v1/policy-profiles") return fulfill(route, []);
    if (path === "/v1/skills") return fulfill(route, { skills: [], diagnostics: [] });
    if (path === "/v1/global-heroes" && method === "GET") {
      return fulfill(route, created ? [{ id: "code-reviewer", name: "Code reviewer", path: "/home/heroes/code-reviewer/hero.md", digest }] : []);
    }
    if (path === "/v1/global-heroes" && method === "POST") {
      const body = JSON.parse(route.request().postData() ?? "{}");
      const doc = body.document as Record<string, unknown>;
      created = doc;
      return fulfill(route, { id: doc.handle, name: doc.name, path: `/home/heroes/${doc.handle}/hero.md`, digest, document: doc }, 201);
    }
    return route.abort();
  });
  await page.goto("/heroes");
  // An empty catalog opens the starting point by itself.
  await page.getByRole("button", { name: "Use the Code reviewer template" }).click();
  await expect(page.getByText("Configuration was started from", { exact: false })).toBeVisible();
  await expect(page.getByLabel("Name", { exact: true })).toHaveValue("Code reviewer");
  await expect(page.getByLabel("Handle", { exact: true })).toHaveValue("code-reviewer");
  // The template's read-only allowlist is on screen, and nothing was POSTed:
  // the author still has to press Create.
  await expect(page.getByRole("checkbox", { name: "git_readonly" })).toBeChecked();
  await expect(page.getByRole("checkbox", { name: "bash" })).not.toBeChecked();
  expect(created).toBeUndefined();
  await page.getByRole("button", { name: "Create", exact: true }).click();
  await expect.poll(() => created).toBeTruthy();
  expect((created as { authority: string }).authority).toBe("read_only");
  expect(created).toMatchObject({ permissionCeiling: "discuss", allowedTools: ["read", "ls", "grep", "find", "git_readonly"] });
});

test("archiving takes a Hero out of the catalog, and the archive restores or deletes it", async ({ page }) => {
  const digest = "sha256:" + "f".repeat(64);
  const calls: string[] = [];
  let archived = false;
  await page.route("**/api/worker/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/worker", "");
    const query = new URL(route.request().url()).search;
    if (await tryFulfillHarnessRoutes(route)) return;
    const method = route.request().method();
    if (path === "/v1/projects") return fulfill(route, []);
    if (path === "/v1/provider-profiles") return fulfill(route, [provider]);
    if (path === "/v1/model-profiles") return fulfill(route, [model]);
    if (path === "/v1/policy-profiles") return fulfill(route, []);
    if (path === "/v1/skills") return fulfill(route, { skills: [], diagnostics: [] });
    if (path === "/v1/global-heroes" && method === "GET") {
      // ?archived=1 reads the archive; the two lists never overlap.
      const row = { id: "security-reviewer", name: "Security Reviewer", path: "/home/heroes/security-reviewer/hero.md", digest };
      return fulfill(route, query.includes("archived=1") ? (archived ? [row] : []) : (archived ? [] : [row]));
    }
    if (path === "/v1/global-heroes/security-reviewer" && method === "GET") {
      return fulfill(route, { id: "security-reviewer", name: "Security Reviewer", path: "/home/heroes/security-reviewer/hero.md", digest, document: documentFixture() });
    }
    if (path === "/v1/global-heroes/security-reviewer/archive" || path === "/v1/global-heroes/security-reviewer/restore") {
      calls.push(path);
      archived = path.endsWith("/archive");
      return fulfill(route, { heroId: "security-reviewer", archived });
    }
    return route.abort();
  });
  await page.goto("/heroes");
  await expect(page.getByLabel("Name", { exact: true })).toHaveValue("Security Reviewer");

  // Archive asks first: it removes the Hero from new Runs, which is not
  // something to do on a stray click.
  await page.getByRole("button", { name: "Archive", exact: true }).click();
  const confirm = page.getByRole("dialog", { name: "Archive “Security Reviewer”?" });
  await expect(confirm).toBeVisible();
  await confirm.getByRole("button", { name: "Archive", exact: true }).click();
  await expect.poll(() => calls.length).toBe(1);
  // Gone from the catalog the aside lists.
  await expect(page.getByRole("option", { name: /Security Reviewer/ })).toHaveCount(0);

  // The Archived filter reads the archive and offers the two ways back.
  await page.getByRole("button", { name: "Archived", exact: true }).click();
  const row = page.getByRole("listitem").filter({ hasText: "Security Reviewer" });
  await expect(row).toBeVisible();
  await row.getByRole("button", { name: "Restore Security Reviewer" }).click();
  await expect.poll(() => calls.length).toBe(2);
  await expect(page.getByText("No archived Heroes")).toBeVisible();

  // Back on the catalog, the Hero is offered again.
  await page.getByRole("button", { name: "Current", exact: true }).click();
  await expect(page.getByRole("option", { name: /Security Reviewer/ })).toBeVisible();
});

for (const viewport of [{ width: 1280, height: 800 }, { width: 390, height: 844 }]) {
  test(`global Heroes editor is usable at ${viewport.width}x${viewport.height}`, async ({ page }) => {
    await page.setViewportSize(viewport);
    await mockHeroes(page);
    await page.goto("/heroes");
    await expect(page.getByRole("heading", { name: "Heroes", level: 1 })).toBeVisible();
    await expect(page.getByLabel("Name", { exact: true })).toHaveValue("Security Reviewer");
    await expect(page.getByLabel("Handle", { exact: true })).toHaveValue("security-reviewer");
    await expect(page.getByText("/home/heroes/security-reviewer/hero.md", { exact: true })).toBeVisible();
    await expect(page.getByLabel("Hero prompt")).toHaveValue("Review evidence independently.");
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);
    if (viewport.width < 500) {
      await page.getByTestId("heroes-page").getByRole("button", { name: "Heroes", exact: true }).click();
      await expect(page.getByRole("option", { name: /Security Reviewer/ })).toBeVisible();
    }
  });
}

test("delegation kill switch flips immediately and banners the editor", async ({ page }) => {
  await mockHeroes(page);
  await page.goto("/heroes");
  await page.getByRole("option", { name: /Security Reviewer/ }).click();
  const toggle = page.getByLabel("Allow Host to delegate to this Hero");
  await expect(toggle).toBeChecked();
  await expect(page.locator(".global-hero-delegation-banner")).toHaveCount(0);

  await toggle.click();
  await expect(toggle).not.toBeChecked();
  await expect(page.locator(".global-hero-delegation-banner")).toContainText("Host cannot delegate to this Hero");
  await expect(page.getByText(/Revocation epoch 1/)).toBeVisible();

  await toggle.click();
  await expect(toggle).toBeChecked();
  await expect(page.locator(".global-hero-delegation-banner")).toHaveCount(0);
});

test("budget presets fill the six numbers and editing flips to custom", async ({ page }) => {
  await mockHeroes(page);
  await page.goto("/heroes");
  await page.getByRole("option", { name: /Security Reviewer/ }).click();
  const group = page.getByRole("group", { name: "Budget preset" });
  await expect(group.getByRole("button", { name: "Standard" })).toHaveAttribute("aria-pressed", "true");

  await group.getByRole("button", { name: "Large" }).click();
  await expect(page.getByLabel("Max model calls")).toHaveValue("12");
  await expect(page.getByLabel("Max tool calls")).toHaveValue("24");
  await expect(page.getByLabel("Max total tokens")).toHaveValue("80000");
  await expect(page.getByLabel("Max output tokens")).toHaveValue("16000");
  await expect(page.getByLabel("Max cost (USD micros)")).toHaveValue("400000");
  await expect(page.getByLabel("Max wall time (ms)")).toHaveValue("600000");
  await expect(group.getByRole("button", { name: "Large" })).toHaveAttribute("aria-pressed", "true");

  await page.getByLabel("Max model calls").fill("13");
  await expect(group.getByRole("button", { name: "Custom" })).toHaveAttribute("aria-pressed", "true");
});

test("export shows the digest then downloads the published revision bytes", async ({ page }) => {
  await mockHeroes(page);
  await page.goto("/heroes");
  await page.getByRole("option", { name: /Security Reviewer/ }).click();
  await page.getByRole("button", { name: "Export", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Export published hero.md" });
  await expect(dialog).toContainText("security-reviewer@v000001.md");
  await expect(dialog).toContainText("sha256:" + "c".repeat(64));

  const [download] = await Promise.all([
    page.waitForEvent("download"),
    dialog.getByRole("button", { name: "Download" }).click(),
  ]);
  expect(download.suggestedFilename()).toBe("security-reviewer@v000001.md");
  const stream = await download.createReadStream();
  const content = await new Promise<string>((resolve, reject) => {
    let data = "";
    stream.on("data", (chunk) => { data += chunk; });
    stream.on("end", () => resolve(data));
    stream.on("error", reject);
  });
  expect(content).toContain("handle: security-reviewer");
  await expect(dialog).toHaveCount(0);
});
