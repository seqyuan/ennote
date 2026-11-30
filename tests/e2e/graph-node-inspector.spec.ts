import { expect, test, type Page, type Route } from "@playwright/test";
import { openSession, tryFulfillHarnessRoutes } from "./harness";

const now = "2026-08-07T00:00:00Z";
const project = { id: "inspector-proj", name: "Inspector", description: "", status: "active", createdAt: now, updatedAt: now };
const session = { id: "inspector-sess", projectId: project.id, title: "Inspector session", status: "active",
  activeLeafMessageId: "m1", createdAt: now, updatedAt: now };

const run = { runId: "run-inspector", sessionId: session.id, projectId: project.id, flowVersionId: "v1",
  manifestDigest: "a".repeat(64), state: "completed", totalTokensUsed: 100, inputs: { name: "Inspected flow" },
  createdAt: now, updatedAt: now };

// collector carries a full checkpoint: a goal, an attempt count, a child Run, an
// object output and a decided clause. summariser has no checkpoint at all.
const nodes = [
  { runId: run.runId, taskIndex: 0, handle: "collector", terminalState: "completed", goalText: "collect the marker",
    attempts: 2, childRunId: "child-run-0001",
    outputRef: { marker: "inspector-e2e", count: 3 },
    acceptanceVerdict: { result: "holds",
      checks: [{ check: "json-valid", verdict: "holds", code: "ok", detail: "outputs/data.json parsed" }] },
    createdAt: now },
  { runId: run.runId, taskIndex: 1, handle: "summariser", terminalState: "completed", goalText: "summarise", createdAt: now },
];

function fulfill(route: Route, data: unknown) {
  return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ data }) });
}

async function openGraphTab(page: Page) {
  await page.route("**/api/worker/v1/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    if (path === "/v1/projects") return fulfill(route, [project]);
    if (path === "/v1/provider-profiles" || path === "/v1/model-profiles" || path === "/v1/policy-profiles") return fulfill(route, []);
    if (path === `/v1/projects/${project.id}/sessions`) return fulfill(route, [session]);
    if (path === `/v1/sessions/${session.id}/graph-runs`) return fulfill(route, [run]);
    if (path === `/v1/sessions/${session.id}/graph-runs/${run.runId}`) return fulfill(route, { run, nodes, flowVersion: 1 });
    if (path === `/v1/sessions/${session.id}`) return fulfill(route, session);
    if (path === `/v1/sessions/${session.id}/active-run`) return fulfill(route, null);
    if (path === `/v1/sessions/${session.id}/messages`) return fulfill(route, { messages: [], hasMore: false, activeLeafMessageId: null });
    return route.abort();
  });
  await openSession(page, { projectId: project.id, sessionId: session.id });
  await page.getByTitle("Show panel").click();
  await page.getByRole("tab", { name: "Graphs" }).click();
}

const card = (page: Page) => page.getByTestId("graph-run-card").filter({ hasText: "Inspected flow" });
const nodeRow = (page: Page, handle: string) => card(page).locator("li").filter({ hasText: handle }).getByRole("button");

test("a node row expands a read-only checkpoint inspector", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await openGraphTab(page);

  // The newest run is expanded, but its nodes start collapsed: no inspector yet.
  await expect(page.getByTestId("graph-node-inspector")).toHaveCount(0);

  await nodeRow(page, "collector").click();
  const inspector = card(page).getByTestId("graph-node-inspector");
  await expect(inspector).toBeVisible();
  await expect(inspector).toContainText("collect the marker");
  await expect(inspector).toContainText("child-run-0001");
  // The acceptance check is rendered with its verdict, code and diagnostic.
  await expect(inspector).toContainText("json-valid");
  await expect(inspector).toContainText("outputs/data.json parsed");
  // The object output is pretty-printed JSON, not "[object Object]".
  const output = inspector.getByTestId("graph-node-output");
  await expect(output).toContainText('"marker": "inspector-e2e"');
  await expect(output).toContainText('"count": 3');

  // Collapsing the row hides the inspector again.
  await nodeRow(page, "collector").click();
  await expect(page.getByTestId("graph-node-inspector")).toHaveCount(0);

  // A node without a checkpoint says so rather than rendering an empty box.
  await nodeRow(page, "summariser").click();
  await expect(card(page).getByTestId("graph-node-inspector")).toContainText("No checkpoint yet.");
  await expect(card(page).getByTestId("graph-node-output")).toHaveCount(0);
});