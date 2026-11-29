#!/usr/bin/env node
/**
 * E2e flake report.
 *
 * CI keeps `retries: 2` so a transient browser hiccup does not block a merge,
 * but "failed twice, passed on the third try" reports green and hides real
 * instability. This reads the JSON report Playwright writes in CI and names
 * every spec that needed a retry to pass, on stdout and in the job summary.
 * It reports, never gates: the retry policy stays where it is.
 *
 * Usage: node scripts/report-e2e-flakes.mjs [results.json]
 */
import { appendFileSync, readFileSync } from "node:fs";

const REPORT_PATH = process.argv[2] ?? "test-results/results.json";

function flakes(report) {
  const found = [];
  const walk = (suites, trail) => {
    for (const suite of suites ?? []) {
      const title = [...trail, suite.title].filter(Boolean).join(" › ");
      for (const spec of suite.specs ?? []) {
        for (const test of spec.tests ?? []) {
          const results = test.results ?? [];
          const last = results[results.length - 1];
          if (results.length > 1 && last?.status === "passed") {
            found.push({ name: `${title} › ${spec.title}`, attempts: results.length });
          }
        }
      }
      walk(suite.suites, [...trail, suite.title]);
    }
  };
  walk(report.suites, []);
  return found;
}

function main() {
  let report;
  try {
    report = JSON.parse(readFileSync(REPORT_PATH, "utf8"));
  } catch {
    console.log(`No e2e JSON report at ${REPORT_PATH}; nothing to report.`);
    return 0;
  }
  const found = flakes(report);
  if (found.length === 0) {
    console.log("E2e flake report: no spec needed a retry to pass.");
    return 0;
  }
  const lines = found.map((flake) => `- ${flake.name} (passed on attempt ${flake.attempts})`);
  console.log(`E2e flake report: ${found.length} spec(s) passed only after a retry:`);
  for (const line of lines) console.log(line);
  if (process.env.GITHUB_STEP_SUMMARY) {
    appendFileSync(process.env.GITHUB_STEP_SUMMARY,
      `## E2e flakes\n\n${found.length} spec(s) passed only after a retry:\n\n${lines.join("\n")}\n`);
  }
  return 0;
}

process.exit(main());