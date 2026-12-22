import { expect, test, type Page, type Route } from "@playwright/test";
import { openSession, tryFulfillHarnessRoutes } from "./harness";

const now = "2026-08-07T00:00:00Z";
const project = { id: "mini-proj", name: "Mini", description: "", status: "active", createdAt: now, updatedAt: now };
const session = { id: "mini-sess", projectId: project.id, title: "Mini session", status: "active",
  activeLeafMessageId: "m1", createdAt: now, updatedAt: now };

function fulfill(route: Route, data: unknown) {
  return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ data }) });
}

async function mockMini(page: Page) {
  await page.route("**/api/worker/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    if (path === "/v1/projects") return fulfill(route, [project]);
    if (path === "/v1/provider-profiles" || path === "/v1/model-profiles" || path === "/v1/policy-profiles") return fulfill(route, []);
    if (path === `/v1/projects/${project.id}/sessions`) return fulfill(route, [session]);
    if (path === `/v1/sessions/${session.id}`) return fulfill(route, session);
    if (path === `/v1/sessions/${session.id}/active-run`) return fulfill(route, null);
    if (path === `/v1/sessions/${session.id}/graph-runs`) return fulfill(route, []);
    if (path === `/v1/sessions/${session.id}/messages`) return fulfill(route, { messages: [], hasMore: false, activeLeafMessageId: null });
    if (path.startsWith("/v1/attention")) return fulfill(route, { items: [] });
    return route.abort();
  });
  await openSession(page, { projectId: project.id, sessionId: session.id });
}

const main = (page: Page) => page.getByRole("button", { name: "Open Run Monitor" });

test("the mini status bar shows run state and drills down into the Run Monitor", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await mockMini(page);

  // The bar is visible in the top bar with the idle run state, panel closed.
  await expect(main(page)).toBeVisible();
  await expect(main(page)).toContainText("idle");

  // Clicking it opens the right panel on the Run Monitor channel.
  await main(page).click();
  await expect(page.getByRole("tab", { name: "Run Monitor" })).toBeVisible();
});

test("Ctrl+Shift+S hides the mini status bar and restores it", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  // The bar's SSR markup is visible before hydration registers the shortcut
  // listener; an immediate press can land pre-hydration and be lost. Seed the
  // preference hidden so the client-only restore button is a deterministic
  // hydration signal before pressing. Key mirrors miniStatusKey("mini-proj").
  await page.addInitScript(() => {
    window.localStorage.setItem("ennote:mini-status:v1:mini-proj", JSON.stringify({ hidden: true }));
  });
  await mockMini(page);

  const restore = page.getByRole("button", { name: "Show status bar (⌘⇧S)" });
  await expect(restore).toBeVisible();
  await page.keyboard.press("Control+Shift+S");
  await expect(main(page)).toBeVisible();
  await expect(restore).toHaveCount(0);

  await page.keyboard.press("Control+Shift+S");
  await expect(main(page)).toHaveCount(0);
  await expect(restore).toBeVisible();
});