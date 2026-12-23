import { expect, test, type Page, type Route } from "@playwright/test";
import { selectProject, tryFulfillHarnessRoutes } from "./harness";
import { subscribedFrame } from "./session-feed";

const project = { id: "inline-project", name: "Inline workspace", description: "", status: "active",
  createdAt: "2026-08-04T00:00:00Z", updatedAt: "2026-08-04T00:00:00Z" };
const session = { id: "inline-session", projectId: project.id, title: "Inline delegation", status: "active",
  activeLeafMessageId: "m4", createdAt: "2026-08-04T00:00:00Z", updatedAt: "2026-08-04T00:00:04Z" };
const policies = ["discuss", "ask", "auto"].map(mode => ({ id: `builtin-tool-${mode}-v1`, name: mode,
  kind: "tool", version: 1, config: { mode }, status: "active", createdAt: "2026-08-04T00:00:00Z", updatedAt: "2026-08-04T00:00:00Z" }));
const provider = { id: "provider", name: "anthropic", providerType: "openai-compatible", baseUrl: "https://example.test",
  apiKey: "test", status: "active", createdAt: "2026-08-04T00:00:00Z", updatedAt: "2026-08-04T00:00:00Z" };
const model = { id: "model-inline", providerId: provider.id, modelName: "inline-model", displayName: "Inline Model",
  contextWindow: 32000, maxOutputTokens: 2048, supportsVision: false, supportsToolUse: true, supportsThinking: true,
  thinkingDialect: "openai_reasoning_effort", supportedThinkingEfforts: ["default"], isDefault: true, status: "active",
  createdAt: "2026-08-04T00:00:00Z", updatedAt: "2026-08-04T00:00:00Z" };
const parentRun = { id: "parent-run", turnId: "turn", sessionId: session.id, runKind: "agent", attempt: 1,
  status: "waiting_children", commitFormatVersion: 1, executionDepth: 0, publishMode: "public_final",
  speakerSnapshot: { kind: "host", displayName: "Host" }, contextSnapshot: {}, requestedConfig: {}, effectiveConfig: {},
  createdAt: "2026-08-04T00:00:00Z" };

const inlineSpec = { prompt: "You are a security reviewer. Inspect the diff and report evidence-backed findings.",
  allowedTools: ["read", "grep"], write: false };

function message(id: string, parentMessageId: string | undefined, role: "user" | "assistant" | "tool", parts: unknown[], runId?: string) {
  return { id, sessionId: session.id, parentMessageId, role, status: "complete", runId, speakerKind: role === "assistant" ? "host" : "user",
    speakerSnapshot: role === "assistant" ? { kind: "host", displayName: "Host" } : { kind: "user", displayName: "User" },
    visibility: "public", parts, createdAt: `2026-08-04T00:00:0${id.slice(-1)}Z` };
}

async function fulfill(route: Route, data: unknown) {
  await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ data }) });
}

async function selectSession(page: Page) {
  await page.goto("/");
  await selectProject(page, project.name);
  await page.getByRole("button", { name: session.title, exact: true }).click();
}

function commonRoute(path: string, route: Route) {
  if (path === "/v1/projects") return fulfill(route, [project]);
  if (path === "/v1/policy-profiles") return fulfill(route, policies);
  if (path === "/v1/provider-profiles") return fulfill(route, [provider]);
  if (path === "/v1/model-profiles") return fulfill(route, [model]);
  if (path === `/v1/projects/${project.id}/sessions`) return fulfill(route, [session]);
  if (path === `/v1/sessions/${session.id}`) return fulfill(route, session);
  if (path === `/v1/sessions/${session.id}/compactions` || path === `/v1/sessions/${session.id}/branches`) return fulfill(route, []);
  if (path === `/v1/sessions/${session.id}/recovery`) return fulfill(route, null);
  return null;
}

test("inline delegation approval shows the Host-authored prompt, tools and write request", async ({ page }) => {
  const approval = { id: "approval", runId: parentRun.id, sessionId: session.id, iteration: 1, batchDigest: "digest",
    status: "pending", requestedAt: "2026-08-04T00:00:01Z", items: [{ callIndex: 0, toolCallId: "delegate-call",
      toolName: "delegate_tasks", riskClass: "delegation", argumentsPreview: "{}", delegations: [{ name: "review-auth",
        hero: "", inline: { promptSummary: inlineSpec.prompt, model: "provider/inline-model",
          allowedTools: ["read", "grep"], write: true },
        goalPreview: "Review the auth change.", outputContract: "text-v1",
        budget: { maxModelCalls: 4, maxToolCalls: 8, maxTotalTokens: 20000, maxOutputTokens: 4000,
          maxCostUsdMicros: 100000, maxWallTimeMs: 120000 } }] }] };
  await page.route("**/api/worker/v1/**", async route => {
    const path = new URL(route.request().url()).pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    const common = commonRoute(path, route);
    if (common) return common;
    if (path === `/v1/sessions/${session.id}/messages`) return fulfill(route, { messages: [], hasMore: false });
    if (path === `/v1/sessions/${session.id}/active-run`) return fulfill(route, {
      run: { ...parentRun, status: "waiting_delegation_admission" }, pendingApproval: approval,
    });
    if (path === `/v1/sessions/${session.id}/events`) return route.fulfill({ status: 200, contentType: "text/event-stream",
      body: subscribedFrame({ activeRun: { ...parentRun, status: "waiting_delegation_admission" }, pendingApproval: approval,
        queuedInputs: [], checkpoints: [], delegationActive: false }) });
    if (path === `/v1/runs/${parentRun.id}/events`) return route.fulfill({ status: 200, contentType: "text/event-stream", body: "" });
    return route.abort();
  });

  await selectSession(page);
  await expect(page.getByText("Delegation approval required", { exact: true })).toBeVisible();
  await expect(page.getByText("Temporary Hero (Host-authored)", { exact: true })).toBeVisible();
  await expect(page.getByText(inlineSpec.prompt, { exact: true })).toBeVisible();
  await expect(page.getByText(/Tools: read, grep · provider\/inline-model · requests write/)).toBeVisible();
});

test("a completed inline child can be saved as an unsaved Hero draft", async ({ page }) => {
  const messages = [
    message("m1", undefined, "user", [{ type: "text", text: "Review the auth change." }]),
    message("m2", "m1", "assistant", [{ type: "tool_call", toolCall: { id: "delegate-call", name: "delegate_tasks",
      arguments: { tasks: [{ name: "review-auth", inline: inlineSpec, goal: "Review the auth change.",
        budget: { maxModelCalls: 4, maxToolCalls: 8 } }] } } }], parentRun.id),
    message("m3", "m2", "tool", [{ type: "tool_result", toolResult: { toolCallId: "delegate-call", toolName: "delegate_tasks",
      content: "{\"status\":\"settled\"}", isError: false } }], parentRun.id),
    message("m4", "m3", "assistant", [{ type: "text", text: "The review is complete." }], parentRun.id),
  ];
  await page.route("**/api/worker/v1/**", async route => {
    const path = new URL(route.request().url()).pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    const common = commonRoute(path, route);
    if (common) return common;
    if (path === `/v1/sessions/${session.id}/active-run`) return fulfill(route, null);
    if (path === `/v1/sessions/${session.id}/messages`) return fulfill(route, { messages, hasMore: false, activeLeafMessageId: "m4" });
    if (path === "/v1/global-heroes") return fulfill(route, []);
    if (path === "/v1/skills") return fulfill(route, { skills: [] });
    if (path === `/v1/runs/${parentRun.id}/children`) {
      return fulfill(route, { parentRunId: parentRun.id, groups: [{ id: "group", parentToolCallId: "delegate-call",
        strategy: "single", status: "settled", createdAt: "2026-08-04T00:00:02Z",
        children: [{ itemId: "item", childRunId: "child", name: "review-auth", heroHandle: "review-auth",
          heroDisplayName: "review-auth", itemStatus: "succeeded", runStatus: "succeeded",
          createdAt: "2026-08-04T00:00:02Z", result: { status: "completed", summary: "No issues found." } }] }] });
    }
    return route.abort();
  });

  await selectSession(page);
  // The task card labels the temporary Hero instead of a published handle.
  await expect(page.getByText("Temporary Hero (written by Host in this Run)")).toBeVisible();
  await expect(page.locator('[data-child-run-id="child"] .child-run-status')).toContainText("Completed", { timeout: 5000 });

  await page.getByRole("button", { name: "Save temporary Hero review-auth as a draft" }).click();
  await expect(page.getByTestId("heroes-page")).toBeVisible();
  // The draft opens UNSAVED with the Host-authored prompt; Create is still explicit.
  await expect(page.getByLabel("Hero prompt")).toHaveValue(inlineSpec.prompt);
  await expect(page.getByRole("button", { name: "Create", exact: true })).toBeVisible();
});