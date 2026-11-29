import { defineConfig } from "vitest/config";
import path from "path";

export default defineConfig({
  test: {
    globals: true,
    environment: "node",
    include: ["tests/**/*.test.{ts,tsx}"],
    exclude: ["node_modules", ".next", "ennoworker"],
    // Measurement, not a gate: no thresholds. The report says where the
    // assertions are thin; review decides what to do about it.
    coverage: {
      provider: "v8",
      reportsDirectory: ".coverage",
      reporter: ["text", "html", "json-summary"],
      include: ["components/**", "hooks/**", "lib/**", "app/**"],
      exclude: ["**/*.gen.ts", "lib/locales/**"],
    },
  },
  resolve: {
    alias: {
      "@": path.resolve(__dirname),
    },
  },
});
