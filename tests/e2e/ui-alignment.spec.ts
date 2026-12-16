import { expect, test, type Page, type Route } from "@playwright/test";
import { selectProject, tryFulfillHarnessRoutes } from "./harness";

const project = { id: "ui-project", name: "UI project", description: "", status: "active", createdAt: "2026-07-30T00:00:00Z", updatedAt: "2026-07-30T00:00:00Z" };
const workspace = { id: "workspace", projectId: project.id, kind: "local", hostPath: "/tmp/ui-project", virtualPath: "/workspace", status: "active", pathFingerprint: "fingerprint", createdAt: "2026-07-30T00:00:00Z" };
const policies = ["discuss", "ask", "auto"].map((mode) => ({ id: `builtin-tool-${mode}-v1`, name: mode, kind: "tool", version: 1, config: { mode }, status: "active", createdAt: "2026-07-30T00:00:00Z", updatedAt: "2026-07-30T00:00:00Z" }));
// A configured provider suppresses the first-run Models settings auto-open,
// so these tests control the dialog themselves.
const provider = { id: "ui-provider", name: "UI provider", providerType: "openai-compatible", baseUrl: "https://example.test", credentialConfigured: true, status: "active", createdAt: "2026-07-30T00:00:00Z", updatedAt: "2026-07-30T00:00:00Z" };
const files = [
  { name: "src", path: "/workspace/src", isDir: true, size: 0, modifiedAt: "2026-07-30T00:00:00Z" },
  { name: "README.md", path: "/workspace/README.md", isDir: false, size: 28, modifiedAt: "2026-07-30T00:00:00Z" },
];

async function fulfill(route: Route, data: unknown) {
  await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ data }) });
}

async function mockUI(page: Page) {
  await page.route("**/api/worker/v1/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/worker", "");
    if (await tryFulfillHarnessRoutes(route)) return;
    if (path === "/v1/projects") return fulfill(route, [project]);
    if (path === "/v1/provider-profiles") return fulfill(route, [provider]);
    if (path === "/v1/model-profiles") return fulfill(route, []);
    if (path === "/v1/policy-profiles") return fulfill(route, policies);
    if (path === `/v1/projects/${project.id}/workspace`) return fulfill(route, workspace);
    if (path === `/v1/projects/${project.id}/sessions`) return fulfill(route, []);
    if (path === `/v1/projects/${project.id}/files`) {
      const requested = url.searchParams.get("path");
      return fulfill(route, requested === "/workspace/src"
        ? [{ name: "main.ts", path: "/workspace/src/main.ts", isDir: false, size: 30, modifiedAt: "2026-07-30T00:00:00Z" }]
        : files);
    }
    if (path === `/v1/projects/${project.id}/files/content`) {
      const requested = url.searchParams.get("path");
      return route.fulfill({
        status: 200,
        contentType: requested?.endsWith(".md") ? "text/markdown" : "text/typescript",
        body: requested?.endsWith(".md") ? "# UI preview\n\nRendered markdown." : "export const ready = true;\n",
      });
    }
    return route.abort();
  });
}

test("file panel renders Markdown, code, and a floating preview", async ({ page }) => {
  await mockUI(page);
  await page.goto("/");
  await selectProject(page, project.name);
  await expect(page.locator(".conversation-header")).toHaveCount(0);
  await page.getByTitle("Show panel").click();
  await page.getByTitle("/workspace/README.md").click();
  await expect(page.locator(".file-markdown")).toContainText("Rendered markdown");
  await page.getByRole("tab", { name: "Files" }).click();
  await page.getByLabel("Preview README.md in a floating window").click();
  await expect(page.getByRole("dialog", { name: "Preview README.md" })).toBeVisible();
  await page.getByLabel("Close preview").click();
  await page.getByTitle("/workspace/src").click();
  await page.getByTitle("/workspace/src/main.ts").click();
  await expect(page.locator(".file-code")).toContainText("ready");
});

test("settings is a flat page over an inert shell and the theme preference stays synchronized", async ({ page }) => {
  await mockUI(page);
  await page.goto("/");
  await page.getByRole("button", { name: "Switch to dark mode" }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await page.getByRole("button", { name: "Settings", exact: true }).click();
  await expect(page.getByRole("region", { name: "Settings" })).toBeVisible();
  await expect(page.locator(".app-shell")).toHaveAttribute("inert", "");
  // The tablist owns only tabs: back link and search are rail chrome outside it.
  const tablist = page.getByRole("tablist");
  await expect(tablist.getByRole("button", { name: "Back to app" })).toHaveCount(0);
  await expect(tablist.getByRole("textbox")).toHaveCount(0);
});

test("settings search filters sections and clears before closing", async ({ page }) => {
  await mockUI(page);
  await page.goto("/");
  await page.getByRole("button", { name: "Settings", exact: true }).click();

  const search = page.getByRole("textbox", { name: "Search settings" });
  await expect(search).toBeVisible();
  await search.fill("api keys");
  await expect(page.getByRole("tab", { name: "Models" })).toBeVisible();
  await expect(page.getByRole("tab", { name: "Policies" })).toHaveCount(0);

  await search.press("Enter");
  await expect(page.getByRole("tab", { name: "Models" })).toHaveAttribute("aria-selected", "true");

  await search.fill("zzz");
  await expect(page.getByText(/No settings match/)).toBeVisible();

  // First Escape clears the query; the second closes the settings page.
  await search.press("Escape");
  await expect(search).toHaveValue("");
  await expect(page.getByRole("region", { name: "Settings" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("region", { name: "Settings" })).toHaveCount(0);
  await expect(page.locator(".app-shell")).not.toHaveAttribute("inert", "");
});

test.describe("mobile", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  test("the full-screen file panel has a visible return action", async ({ page }) => {
    await mockUI(page);
    await page.goto("/");
    await page.getByTitle("Show panel").click();
    const back = page.getByRole("button", { name: "Back to conversation" });
    await expect(back).toBeVisible();
    await back.click();
    await expect(page.locator(".right-panel-container")).toBeHidden();
    await expect(page.locator(".conversation-header")).toHaveCount(0);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
  });
});
