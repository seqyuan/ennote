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

// Two dispatches of collector: the first attempt counted 3, a retry counted 4.
// Each dispatch is its own delegation group keyed by the flow tool-call prefix.
const childPage = {
  parentRunId: run.runId,
  groups: [
    { id: "grp-1", parentToolCallId: `flow:${run.runId}:collector:100`, strategy: "single", status: "settled", createdAt: now,
      children: [{ itemId: "i1", name: "collector", heroHandle: "h", heroDisplayName: "H", itemStatus: "failed",
        childRunId: "child-run-0000", errorCode: "acceptance_failed", createdAt: now,
        result: { status: "completed", summary: "first", payload: { marker: "inspector-e2e", count: 3 },
          artifactRefs: [{ artifactId: "art-data", name: "data.csv", kind: "table", mimeType: "text/csv", sizeBytes: 10, sha256: "x" }] } }] },
    { id: "grp-2", parentToolCallId: `flow:${run.runId}:collector:200`, strategy: "single", status: "settled", createdAt: "2026-08-07T00:05:00Z",
      children: [{ itemId: "i2", name: "collector", heroHandle: "h", heroDisplayName: "H", itemStatus: "succeeded",
        childRunId: "child-run-0001", createdAt: "2026-08-07T00:05:00Z",
        result: { status: "completed", summary: "retry", payload: { marker: "inspector-e2e", count: 4 },
          artifactRefs: [{ artifactId: "art-report", name: "report.md", kind: "text", mimeType: "text/markdown", sizeBytes: 10, sha256: "x" }] } }] },
  ],
};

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
    if (path === `/v1/runs/${run.runId}/children`) return fulfill(route, childPage);
    if (path === `/v1/sessions/${session.id}`) return fulfill(route, session);
    if (path === `/v1/sessions/${session.id}/active-run`) return fulfill(route, null);
    if (path === `/v1/sessions/${session.id}/messages`) return fulfill(route, { messages: [], hasMore: false, activeLeafMessageId: null });
    return route.abort();
  });
  await openSession(page, { projectId: project.id, sessionId: session.id });
  await page.getByTitle("Show panel").click();
  await page.getByRole("tab", { name: "Run Monitor" }).click();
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

test("a retried task shows its attempt history and the change since the previous attempt", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await openGraphTab(page);

  await nodeRow(page, "collector").click();
  const inspector = card(page).getByTestId("graph-node-inspector");

  // Both dispatches are listed oldest first, with the failed first attempt's code.
  const list = inspector.getByTestId("graph-attempt-list");
  await expect(list).toContainText("Attempt 1");
  await expect(list).toContainText("Attempt 2");
  await expect(list).toContainText("acceptance_failed");
  await expect(list.locator('[data-attempt-status="failed"]')).toHaveCount(1);
  await expect(list.locator('[data-attempt-status="succeeded"]')).toHaveCount(1);

  // The diff between the two attempts' payloads marks the changed line removed
  // and added, and leaves the unchanged marker line as context.
  const diff = inspector.getByTestId("graph-attempt-diff");
  await expect(diff).toBeVisible();
  await expect(diff.locator('[data-diff-kind="removed"]')).toContainText('"count": 3');
  await expect(diff.locator('[data-diff-kind="added"]')).toContainText('"count": 4');
  await expect(diff.locator('[data-diff-kind="context"]').filter({ hasText: '"marker": "inspector-e2e"' })).toHaveCount(1);

  // A task with a single dispatch has no diff to show.
  await nodeRow(page, "collector").click();
  await nodeRow(page, "summariser").click();
  await expect(card(page).getByTestId("graph-attempt-diff")).toHaveCount(0);
});

test("the run card aggregates the artifacts its tasks produced", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await openGraphTab(page);

  // The expanded run card lists the artifacts gathered from every dispatch's
  // submit_result.artifactRefs, deduplicated, with a way to open each one.
  const outputs = card(page).getByTestId("graph-run-outputs");
  await expect(outputs).toBeVisible();
  await expect(outputs).toContainText("data.csv");
  await expect(outputs).toContainText("report.md");
  await expect(outputs.getByRole("button", { name: "Open report.md" })).toBeVisible();
});