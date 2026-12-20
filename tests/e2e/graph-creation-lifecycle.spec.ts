import { expect, test, type Page, type Route } from "@playwright/test";
import { tryFulfillHarnessRoutes } from "./harness";

// The Graph creation studio, archive lifecycle, and publish pre-check are the
// surfaces added on top of the editor. These tests pin their wiring against a
// stateful mock: a blank/template create POSTs and seeds, archive/restore move a
// Graph between the active catalog and the archive, and the header reports the
// publish verdict without gating Publish.

const now = "2026-08-07T00:00:00Z";
const provider = { id: "provider-1", name: "Local", type: "openai", baseUrl: "http://127.0.0.1:1", apiKeySet: true, status: "active", createdAt: now, updatedAt: now };
const model = { id: "model-1", providerId: provider.id, modelName: "gpt-test", displayName: "Test model", contextTokens: 8000, maxOutputTokens: 1000, status: "active", createdAt: now, updatedAt: now };

type GraphObj = { id: string; name: string; definition: Record<string, unknown>; digest: string };
type GraphPatch = { task?: { id: string; value: Record<string, unknown> }; localHero?: Record<string, unknown> };

function emptyDefinition(id: string, name: string) {
  return { schemaVersion: 1, id, name, budget: { maxTotalTokens: 200000 }, tasks: {} as Record<string, unknown> };
}

function fulfill(route: Route, data: unknown, status = 200) {
  return route.fulfill({ status, contentType: "application/json", body: JSON.stringify({ data }) });
}

function summary(graph: GraphObj) {
  return { id: graph.id, name: graph.name, path: `/home/graphs/${graph.id}/graph.yaml`, digest: graph.digest, latestVersion: 0 };
}

function detail(graph: GraphObj) {
  return { ...summary(graph), definition: graph.definition };
}

async function mockGraphs(page: Page) {
  const state = {
    active: {} as Record<string, GraphObj>,
    archived: {} as Record<string, GraphObj>,
    creates: [] as { id: string; name: string }[],
    patches: [] as GraphPatch[],
    archives: [] as string[],
    restores: [] as string[],
    deletes: [] as string[],
    verdict: { valid: true, diagnostics: [] as { code: string; message: string }[] },
  };

  await page.route("**/api/worker/v1/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    const method = route.request().method();
    if (path === "/v1/projects") return fulfill(route, []);
    if (path === "/v1/provider-profiles") return fulfill(route, [provider]);
    if (path === "/v1/model-profiles") return fulfill(route, [model]);
    if (path === "/v1/policy-profiles") return fulfill(route, []);
    if (path === "/v1/global-heroes") return fulfill(route, []);

    if (path === "/v1/graphs" && method === "GET") {
      const source = url.searchParams.get("archived") === "1" ? state.archived : state.active;
      return fulfill(route, Object.values(source).map(summary));
    }
    if (path === "/v1/graphs" && method === "POST") {
      const body = JSON.parse(route.request().postData() ?? "{}") as { id: string; name: string };
      state.creates.push(body);
      const graph: GraphObj = { id: body.id, name: body.name, definition: emptyDefinition(body.id, body.name), digest: "sha256:" + "a".repeat(64) };
      state.active[body.id] = graph;
      return fulfill(route, detail(graph), 201);
    }

    const match = /^\/v1\/graphs\/([^/]+)(\/.*)?$/.exec(path);
    if (match) {
      const id = match[1];
      const sub = match[2] ?? "";
      const graph = state.active[id];
      if (sub === "/bindings") return fulfill(route, []);
      if (sub === "/versions") return fulfill(route, []);
      if (sub === "/builder") return fulfill(route, { graphId: id, modelProfileId: model.id, messages: [] });
      if (sub === "/publish-check") return fulfill(route, state.verdict);
      if (sub === "/archive" && method === "POST") {
        state.archives.push(id);
        if (graph) { state.archived[id] = graph; delete state.active[id]; }
        return fulfill(route, { graphId: id, archived: true });
      }
      if (sub === "/restore" && method === "POST") {
        state.restores.push(id);
        const archived = state.archived[id];
        if (archived) { state.active[id] = archived; delete state.archived[id]; }
        return fulfill(route, { graphId: id, archived: false });
      }
      if (sub === "" && method === "DELETE") {
        state.deletes.push(id);
        delete state.archived[id];
        return route.fulfill({ status: 204 });
      }
      if (sub === "" && method === "GET") {
        if (!graph) return route.fulfill({ status: 404, contentType: "application/json", body: JSON.stringify({ error: { code: "graph_not_found", message: "missing" } }) });
        return fulfill(route, detail(graph));
      }
      if (sub === "" && method === "PATCH") {
        const body = JSON.parse(route.request().postData() ?? "{}") as GraphPatch;
        state.patches.push(body);
        if (graph && body.task) {
          graph.definition = { ...graph.definition, tasks: { ...(graph.definition.tasks as Record<string, unknown>), [body.task.id]: body.task.value } };
          graph.digest = "sha256:" + String(state.patches.length).padStart(64, "b");
        }
        return fulfill(route, graph ? detail(graph) : { id });
      }
    }
    return route.abort();
  });

  return state;
}

async function gotoGraphs(page: Page) {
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
}

test("an empty catalog offers the studio and a blank create POSTs the Graph", async ({ page }) => {
  const state = await mockGraphs(page);
  await gotoGraphs(page);

  await expect(page.getByText("Create a Graph")).toBeVisible();
  await expect(page.getByRole("button", { name: "Let Builder generate" })).toBeVisible();
  await page.getByRole("button", { name: "Create from blank" }).click();
  await page.getByPlaceholder("rna-seq").fill("my-graph");
  await page.getByLabel("Name", { exact: true }).fill("My Graph");
  await page.getByRole("button", { name: "Create Graph" }).click();

  await expect.poll(() => state.creates.length).toBe(1);
  expect(state.creates[0]).toEqual({ id: "my-graph", name: "My Graph" });
  await expect(page.getByRole("button", { name: "Add Task" })).toBeVisible();
});

test("a template create seeds its Task DAG with a local Hero per Task", async ({ page }) => {
  const state = await mockGraphs(page);
  await gotoGraphs(page);

  await page.getByRole("button", { name: "Use QC review template" }).click();
  // The template pre-fills the id and name; Create seeds the four Tasks.
  await page.getByRole("button", { name: "Create Graph" }).click();

  await expect.poll(() => state.patches.length).toBe(4);
  expect(state.creates[0].id).toBe("qc-review");
  expect(state.patches.map((patch) => patch.task?.id)).toEqual(["inspect", "stats", "audit", "report"]);
  expect(state.patches.every((patch) => patch.localHero)).toBe(true);
});

test("archive moves a Graph to the archive and restore brings it back", async ({ page }) => {
  const state = await mockGraphs(page);
  state.active["rna-seq"] = { id: "rna-seq", name: "RNA-seq", definition: emptyDefinition("rna-seq", "RNA-seq"), digest: "sha256:" + "a".repeat(64) };
  await gotoGraphs(page);
  await expect(page.getByRole("button", { name: "Add Task" })).toBeVisible();

  await page.getByRole("button", { name: "Archive", exact: true }).click();
  const dialog = page.getByRole("alertdialog");
  await expect(dialog).toContainText("Archive “RNA-seq”?");
  await dialog.getByRole("button", { name: "Archive" }).click();
  await expect.poll(() => state.archives.length).toBe(1);

  await page.getByRole("button", { name: "Archived" }).click();
  const row = page.getByRole("listitem");
  await expect(row).toContainText("RNA-seq");
  await row.getByRole("button", { name: "Restore RNA-seq" }).click();
  await expect.poll(() => state.restores.length).toBe(1);
});

test("the header reports the publish verdict without gating Publish", async ({ page }) => {
  const state = await mockGraphs(page);
  const definition = { ...emptyDefinition("rna-seq", "RNA-seq"), tasks: { inspect: { hero: "local/inspect", goal: "Read samples" } } };
  state.active["rna-seq"] = { id: "rna-seq", name: "RNA-seq", definition, digest: "sha256:" + "a".repeat(64) };
  state.verdict = { valid: false, diagnostics: [{ code: "hero_unresolved", message: "Hero explorer@3 not found" }] };
  await gotoGraphs(page);

  await expect(page.getByText("Publish will fail until:")).toBeVisible({ timeout: 5_000 });
  await expect(page.getByText("hero_unresolved: Hero explorer@3 not found")).toBeVisible();
  // The verdict reports; it never disables Publish on its own (the Graph has a Task).
  await expect(page.getByRole("button", { name: "Publish", exact: true })).toBeEnabled();
});