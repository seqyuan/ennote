import { expect, test, type Page, type Route } from "@playwright/test";
import { fulfill, tryFulfillHarnessRoutes } from "./harness";

const now = "2026-08-08T00:00:00Z";
const provider = { id: "provider", name: "anthropic", providerType: "openai-compatible", baseUrl: "https://example.test", apiKey: "test", status: "active", createdAt: now, updatedAt: now };
const model = { id: "model-role", providerId: provider.id, modelName: "role-model", displayName: "Role Model", contextWindow: 32000, maxOutputTokens: 2048, supportsVision: false, supportsToolUse: true, supportsThinking: true, thinkingDialect: "openai_reasoning_effort", supportedThinkingEfforts: ["default", "medium"], isDefault: true, status: "active", createdAt: now, updatedAt: now };

// The draft the mocked model returns. model.ref matches the mocked catalog
// (providerId/modelName) so the form's Create gate (isModelRefAvailable) passes.
function draftDocument(overrides: Record<string, unknown> = {}) {
  return {
    schemaVersion: 1, handle: "generated-reviewer", name: "Generated Reviewer", description: "Reviews a change",
    positioning: "", icon: "bot", color: "neutral",
    model: { ref: "provider/role-model", thinkingEffort: "default", fallbacks: [] },
    skills: [], authority: "read_only", permissionCeiling: "discuss", allowedTools: ["read", "grep"],
    context: { defaultMode: "room", allowedModes: ["room", "task_only"], ownExecutionContinuity: "none" },
    delegation: { admission: "auto_within_budget", allowedCallerKinds: ["host"], allowedStrategies: ["single"], maxInvocationsPerParentRun: 4, maxConcurrentInstances: 2, budgetCeiling: { maxModelCalls: 4, maxToolCalls: 8, maxTotalTokens: 20000, maxOutputTokens: 4000, maxCostUsdMicros: 100000, maxWallTimeMs: 120000 } },
    outputContract: "text-v1", maxLoopIterations: 8, prompt: "Review evidence independently.",
    ...overrides,
  };
}

interface BuilderMockOptions {
  diagnostics?: { code: string; message: string }[];
  sendStatus?: number;
}

async function mockBuilder(page: Page, options: BuilderMockOptions = {}) {
  const state = {
    thread: { id: "thread-1", messages: [] as Record<string, unknown>[], proposal: undefined as Record<string, unknown> | undefined },
    created: undefined as Record<string, unknown> | undefined,
    published: false,
    deleted: 0,
    sent: 0,
  };
  const digest = "sha256:" + "d".repeat(64);
  await page.route("**/api/worker/v1/**", async (route: Route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    const method = route.request().method();
    if (path === "/v1/projects") return fulfill(route, []);
    if (path === "/v1/provider-profiles") return fulfill(route, [provider]);
    if (path === "/v1/model-profiles") return fulfill(route, [model]);
    if (path === "/v1/policy-profiles") return fulfill(route, []);
    if (path === "/v1/skills") return fulfill(route, { skills: [], diagnostics: [] });
    if (path === "/v1/global-heroes" && method === "GET") {
      return fulfill(route, state.created ? [{ id: "generated-reviewer", name: "Generated Reviewer", path: "/home/heroes/generated-reviewer/hero.md", digest }] : []);
    }
    if (path === "/v1/global-heroes" && method === "POST") {
      const body = JSON.parse(route.request().postData() ?? "{}");
      state.created = body.document;
      return fulfill(route, { id: body.document.handle, name: body.document.name, path: `/home/heroes/${body.document.handle}/hero.md`, digest, document: body.document }, 201);
    }
    if (path === "/v1/global-heroes/generated-reviewer/publish") {
      state.published = true;
      return fulfill(route, { heroId: "generated-reviewer", version: 1 }, 201);
    }
    if (path === "/v1/global-heroes/builder/threads" && method === "POST") {
      return fulfill(route, state.thread, 201);
    }
    if (path === "/v1/global-heroes/builder/threads/thread-1" && method === "GET") {
      return fulfill(route, state.thread);
    }
    if (path === "/v1/global-heroes/builder/threads/thread-1" && method === "DELETE") {
      state.deleted += 1;
      return route.fulfill({ status: 204 });
    }
    if (path === "/v1/global-heroes/builder/threads/thread-1/messages" && method === "POST") {
      state.sent += 1;
      if (options.sendStatus && options.sendStatus >= 400) {
        return fulfill(route, { error: { code: "hero_builder_failed", message: "model returned invalid JSON" } }, options.sendStatus);
      }
      const body = JSON.parse(route.request().postData() ?? "{}");
      state.thread.messages = [
        ...state.thread.messages,
        { id: `u${state.sent}`, threadId: "thread-1", ordinal: state.thread.messages.length + 1, role: "user", content: body.instruction, createdAt: now },
        { id: `a${state.sent}`, threadId: "thread-1", ordinal: state.thread.messages.length + 2, role: "assistant", content: "Drafted a reviewer.", createdAt: now },
      ];
      state.thread.proposal = {
        id: `proposal-${state.sent}`, threadId: "thread-1", document: draftDocument(),
        summary: "Drafted a reviewer.", status: "pending",
        diagnostics: options.diagnostics ?? [], createdAt: now,
      };
      return fulfill(route, state.thread, 201);
    }
    return route.abort();
  });
  return state;
}

async function openBuilderAndSend(page: Page, instruction = "make a code reviewer") {
  await page.getByRole("button", { name: "Generate with the Worker" }).click();
  await expect(page.getByLabel("Hero Builder instruction")).toBeEnabled();
  await page.getByLabel("Hero Builder instruction").fill(instruction);
  await page.getByRole("button", { name: "Send Builder instruction" }).click();
}

test("Generate drafts a Hero, Continue seeds the form, and Create posts the draft", async ({ page }) => {
  const state = await mockBuilder(page);
  await page.goto("/heroes");
  await openBuilderAndSend(page);

  // The draft card appears with the model's configuration.
  const card = page.locator(".hero-draft-card");
  await expect(card).toBeVisible();
  await expect(card).toContainText("Generated Reviewer");
  await expect(page.getByRole("button", { name: "Continue configuration" })).toBeEnabled();

  await page.getByRole("button", { name: "Continue configuration" }).click();
  // The form is seeded; the origin banner says the Worker drafted it.
  await expect(page.getByText("Configuration was drafted by the Worker", { exact: false })).toBeVisible();
  await expect(page.getByLabel("Name", { exact: true })).toHaveValue("Generated Reviewer");
  await expect(page.getByLabel("Handle", { exact: true })).toHaveValue("generated-reviewer");
  await expect(page.getByLabel("Hero prompt")).toHaveValue("Review evidence independently.");
  // Nothing was created until Create.
  expect(state.created).toBeUndefined();

  await page.getByRole("button", { name: "Create", exact: true }).click();
  await expect.poll(() => state.created).toBeTruthy();
  expect((state.created as { handle: string }).handle).toBe("generated-reviewer");
  expect((state.created as { allowedTools: string[] }).allowedTools).toEqual(["read", "grep"]);

  await page.getByRole("button", { name: "Publish", exact: true }).click();
  await expect.poll(() => state.published).toBe(true);
});

test("blocking diagnostics disable Continue", async ({ page }) => {
  await mockBuilder(page, { diagnostics: [{ code: "document_invalid", message: "prompt must not be empty" }] });
  await page.goto("/heroes");
  await openBuilderAndSend(page);
  await expect(page.locator(".hero-draft-card")).toBeVisible();
  await expect(page.getByRole("button", { name: "Continue configuration" })).toBeDisabled();
  await expect(page.getByText("Must fix before continuing")).toBeVisible();
});

test("editing the draft card carries the edit into the form", async ({ page }) => {
  const state = await mockBuilder(page);
  await page.goto("/heroes");
  await openBuilderAndSend(page);
  const card = page.locator(".hero-draft-card");
  await card.getByRole("button", { name: "Edit", exact: true }).click();
  await card.getByLabel("Name", { exact: true }).fill("Renamed Reviewer");
  await card.getByRole("button", { name: "Done editing" }).click();
  await page.getByRole("button", { name: "Continue configuration" }).click();
  await expect(page.getByLabel("Name", { exact: true })).toHaveValue("Renamed Reviewer");
  await page.getByRole("button", { name: "Create", exact: true }).click();
  await expect.poll(() => state.created).toBeTruthy();
  expect((state.created as { name: string }).name).toBe("Renamed Reviewer");
});

test("leaving a conversation asks first and discards the thread", async ({ page }) => {
  const state = await mockBuilder(page);
  await page.goto("/heroes");
  await openBuilderAndSend(page);
  await expect(page.locator(".hero-draft-card")).toBeVisible();
  await page.locator(".hero-builder-header .global-hero-back").click();
  const dialog = page.getByRole("dialog", { name: "Leave this conversation?" });
  await expect(dialog).toBeVisible();
  await dialog.getByRole("button", { name: "Leave and discard" }).click();
  await expect.poll(() => state.deleted).toBe(1);
  // Back at the chooser, manual authoring is still reachable.
  await expect(page.getByRole("button", { name: "Create from blank" })).toBeVisible();
});

test("a failed turn keeps the input and never blocks manual creation", async ({ page }) => {
  await mockBuilder(page, { sendStatus: 422 });
  await page.goto("/heroes");
  await page.getByRole("button", { name: "Generate with the Worker" }).click();
  await expect(page.getByLabel("Hero Builder instruction")).toBeEnabled();
  await page.getByLabel("Hero Builder instruction").fill("make a reviewer");
  await page.getByRole("button", { name: "Send Builder instruction" }).click();
  // No proposal card; the input is preserved for a retry.
  await expect(page.locator(".hero-draft-card")).toHaveCount(0);
  await expect(page.getByLabel("Hero Builder instruction")).toHaveValue("make a reviewer");
  // Leaving with no successful turn returns to the chooser; blank creation works.
  await page.locator(".hero-builder-header .global-hero-back").click();
  await page.getByRole("button", { name: "Create from blank" }).click();
  await expect(page.getByRole("button", { name: "Create", exact: true })).toBeVisible();
});
