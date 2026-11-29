import { defineConfig, devices } from "@playwright/test";

export default defineConfig({
  testDir: "tests/e2e",
  // Text snapshots are platform-independent; keep them free of the OS suffix
  // so a macOS-generated contract can be verified by Linux CI.
  snapshotPathTemplate: "{testDir}/__snapshots__/{testFilePath}/{arg}{ext}",
  globalSetup: "./tests/e2e/global-setup.ts",
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 2 : 0,
  workers: process.env.CI ? 1 : 4,
  // The JSON report feeds scripts/report-e2e-flakes.mjs: retries stay, but a
  // spec that only passed on its third attempt is named instead of hidden.
  reporter: process.env.CI
    ? [["html"], ["json", { outputFile: "test-results/results.json" }]]
    : "html",
  use: {
    baseURL: process.env.PLAYWRIGHT_BASE_URL ?? "http://127.0.0.1:45131",
    trace: "on-first-retry",
    // Session cookie seeded by global-setup against the running gate.
    storageState: ".auth/ennote-auth.json",
    launchOptions: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE
      ? { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE }
      : undefined,
  },
  projects: [
    { name: "chromium", use: { ...devices["Desktop Chrome"] } },
  ],
});
