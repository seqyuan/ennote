import { expect, test, type Page, type Route } from "@playwright/test";
import { tryFulfillHarnessRoutes } from "./harness";

// The worktree isolation opt-in rewrites the user's git history, so the editor
// gates enabling it behind a danger confirm and states the non-git fallback.
// These pin the toggle, the confirm gate (both outcomes), and the parallelism
// mutation the editor sends — the Worker side is covered by the Go tests.

const now = "2026-08-07T00:00:00Z";
const provider = { id: "provider-1", name: "Local", type: "openai", baseUrl: "http://127.0.0.1:1", apiKeySet: true, status: "active", createdAt: now, updatedAt: now };
const model = { id: "model-1", providerId: provider.id, modelName: "gpt-test", displayName: "Test model", contextTokens: 8000, maxOutputTokens: 1000, status: "active", createdAt: now, updatedAt: now };

type Parallelism = { max?: number; allowDisjointWriters?: boolean; isolation?: string };
type GraphPatch = { parallelism?: Parallelism; task?: { id: string; value: Record<string, unknown> } };

function fulfill(route: Route, data: unknown, status = 200) {
  return route.fulfill({ status, contentType: "application/json", body: JSON.stringify({ data }) });
}

async function mockGraph(page: Page, parallelism?: Parallelism) {
  const state = {
    definition: {
      schemaVersion: 1, id: "rna-seq", name: "RNA-seq",
      budget: { maxTotalTokens: 200000 }, tasks: {} as Record<string, unknown>,
      ...(parallelism ? { parallelism } : {}),
    } as Record<string, unknown>,
    digest: "sha256:" + "a".repeat(64),
    graphPatches: [] as GraphPatch[],
  };
  const detail = () => ({
    id: "rna-seq", name: "RNA-seq", path: "/home/graphs/rna-seq/graph.yaml",
    digest: state.digest, latestVersion: 0, definition: state.definition,
  });

  await page.route("**/api/worker/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    const method = route.request().method();
    if (path === "/v1/projects") return fulfill(route, []);
    if (path === "/v1/provider-profiles") return fulfill(route, [provider]);
    if (path === "/v1/model-profiles") return fulfill(route, [model]);
    if (path === "/v1/policy-profiles") return fulfill(route, []);
    if (path === "/v1/global-heroes") return fulfill(route, []);
    if (path === "/v1/graphs" && method === "GET") {
      return fulfill(route, [{ id: "rna-seq", name: "RNA-seq", path: "/home/graphs/rna-seq/graph.yaml", digest: state.digest, latestVersion: 0 }]);
    }
    if (path === "/v1/graphs/rna-seq" && method === "GET") return fulfill(route, detail());
    if (path === "/v1/graphs/rna-seq/bindings") return fulfill(route, []);
    if (path === "/v1/graphs/rna-seq/versions") return fulfill(route, []);
    if (path === "/v1/graphs/rna-seq" && method === "PATCH") {
      const body = JSON.parse(route.request().postData() ?? "{}") as GraphPatch;
      state.graphPatches.push(body);
      if (body.parallelism) state.definition = { ...state.definition, parallelism: body.parallelism };
      state.digest = "sha256:" + String(state.graphPatches.length).padStart(64, "b");
      return fulfill(route, detail());
    }
    if (path === "/v1/graphs/rna-seq/builder") return fulfill(route, { graphId: "rna-seq", modelProfileId: model.id, messages: [] });
    return route.abort();
  });

  return state;
}

async function openGraphs(page: Page) {
  const secret = process.env.ENNOTE_E2E_PASSWORD ?? "preview1234";
  await page.goto("/");
  const headers = { Origin: new URL(page.url()).origin };
  const statusResponse = await page.request.get("/api/auth/status");
  if (statusResponse.ok() && statusResponse.headers()["content-type"]?.includes("application/json")) {
    const status = await statusResponse.json() as { requiresPassword: boolean; authenticated: boolean };
    if (!status.requiresPassword) await page.request.post("/api/auth/setup", { data: { password: secret }, headers });
    if (!status.authenticated) {
      const login = await page.request.post("/api/auth/login", { data: { password: secret }, headers });
      expect(login.ok()).toBe(true);
    }
  }
  await page.goto("/graphs");
  await expect(page.getByRole("button", { name: "Add Task" })).toBeVisible();
}

const isolationToggle = (page: Page) =>
  page.getByRole("checkbox", { name: "Isolate writer tasks in git worktrees" });

test("enabling isolation is gated by a confirm and saves the opt-in", async ({ page }) => {
  const state = await mockGraph(page);
  await openGraphs(page);

  const toggle = isolationToggle(page);
  await expect(toggle).toBeVisible();
  await expect(toggle).not.toBeChecked();
  // The non-git fallback is stated up front, not hidden behind the opt-in.
  await expect(page.getByText("no worktree, no isolation")).toBeVisible();

  await toggle.click();
  const dialog = page.getByRole("alertdialog");
  await expect(dialog).toContainText("Enable worktree isolation?");
  await expect(dialog).toContainText("current HEAD");
  // Cancelling-free path: confirm sends one parallelism mutation.
  await dialog.getByRole("button", { name: "Enable isolation" }).click();

  await expect.poll(() => state.graphPatches.length).toBe(1);
  expect(state.graphPatches[0].parallelism).toEqual({ max: 10, allowDisjointWriters: false, isolation: "worktree" });
  await expect(toggle).toBeChecked();
});

test("cancelling the confirm leaves isolation off and sends no mutation", async ({ page }) => {
  const state = await mockGraph(page);
  await openGraphs(page);

  const toggle = isolationToggle(page);
  await toggle.click();
  const dialog = page.getByRole("alertdialog");
  await expect(dialog).toBeVisible();
  await dialog.getByRole("button", { name: "Cancel" }).click();

  await expect(dialog).toHaveCount(0);
  await expect(toggle).not.toBeChecked();
  expect(state.graphPatches).toHaveLength(0);
});

test("disabling isolation needs no confirm and preserves the other settings", async ({ page }) => {
  const state = await mockGraph(page, { max: 6, allowDisjointWriters: true, isolation: "worktree" });
  await openGraphs(page);

  const toggle = isolationToggle(page);
  await expect(toggle).toBeChecked();
  await toggle.click();

  // No confirm gate on the way out: the mutation lands directly.
  await expect(page.getByRole("alertdialog")).toHaveCount(0);
  await expect.poll(() => state.graphPatches.length).toBe(1);
  expect(state.graphPatches[0].parallelism).toEqual({ max: 6, allowDisjointWriters: true, isolation: "" });
  await expect(toggle).not.toBeChecked();
});