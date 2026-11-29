#!/usr/bin/env node
/**
 * Contract-shape coverage ratchet.
 *
 * TestContractSamples captures what the Worker answers for an operation and
 * generate:contract-samples turns each capture into a typed constant, so `tsc`
 * checks the handler's JSON against the contract. Operations without a sample
 * get none of that: a renamed or dropped field is invisible until a client
 * reads `undefined`. Coverage was 40/152 with no floor, so a new endpoint could
 * let it slide silently.
 *
 * The rule, in the recorded-ceiling shape scripts/check-file-sizes.mjs uses:
 * `scripts/contract-coverage.json` records the sampled operation set, and the
 * set may only grow. Sampling a new operation means adding it to the record;
 * losing a sample fails until it is restored — or, when the operation itself
 * left the contract, until its entry is deliberately deleted from the record.
 * Unsampled operations are reported, not failed: the ratchet stops the slide,
 * it does not demand all 112 at once.
 *
 * The operation inventory comes from lib/worker-api.gen.ts, which CI
 * regenerates from contracts/openapi.yaml and diff-checks before lint runs.
 *
 * Usage:
 *   node scripts/check-contract-coverage.mjs          # check
 *   node scripts/check-contract-coverage.mjs --list   # print unsampled operations
 */
import { readdirSync, readFileSync } from "node:fs";

const RECORD_PATH = "scripts/contract-coverage.json";
const GENERATED_API = "lib/worker-api.gen.ts";
const SAMPLES_DIR = "ennoworker/internal/api/testdata/contract-samples";
const SAMPLE_NAME = /^(?<operation>[A-Za-z][A-Za-z0-9]*)-(?<status>\d{3})\.json$/;

function contractOperations() {
  const source = readFileSync(GENERATED_API, "utf8");
  const operations = new Set();
  for (const match of source.matchAll(/operations\["([A-Za-z0-9]+)"\]/g)) {
    operations.add(match[1]);
  }
  if (operations.size === 0) {
    throw new Error(`${GENERATED_API} declares no operations; run npm run generate:api`);
  }
  return operations;
}

function sampledOperations() {
  const sampled = new Set();
  for (const name of readdirSync(SAMPLES_DIR)) {
    const match = SAMPLE_NAME.exec(name);
    if (!match) {
      throw new Error(`${SAMPLES_DIR}/${name} is not <operationId>-<status>.json`);
    }
    sampled.add(match.groups.operation);
  }
  return sampled;
}

function main() {
  const listOnly = process.argv.includes("--list");
  const declared = contractOperations();
  const sampled = sampledOperations();
  const recorded = new Set(JSON.parse(readFileSync(RECORD_PATH, "utf8")));

  if (listOnly) {
    const unsampled = [...declared].filter((operation) => !sampled.has(operation)).sort();
    console.log(`${sampled.size}/${declared.size} operations sampled; unsampled:`);
    for (const operation of unsampled) console.log(`  ${operation}`);
    return 0;
  }

  const problems = [];
  for (const operation of [...sampled].sort()) {
    if (!declared.has(operation)) {
      problems.push(`${operation}: sample exists but the contract declares no such operation — delete the sample`);
    } else if (!recorded.has(operation)) {
      problems.push(`${operation}: newly sampled — add it to ${RECORD_PATH}`);
    }
  }
  for (const operation of [...recorded].sort()) {
    if (!sampled.has(operation)) {
      problems.push(declared.has(operation)
        ? `${operation}: recorded as sampled but its sample is gone — restore the sample`
        : `${operation}: recorded as sampled but the operation left the contract — delete the entry from ${RECORD_PATH}`);
    }
  }

  if (problems.length > 0) {
    console.error("Contract coverage guard failed:\n");
    for (const line of problems) console.error("  - " + line);
    console.error(`\nCoverage may only grow: record new samples in ${RECORD_PATH}, and delete an entry only when its operation left the contract.`);
    return 1;
  }

  console.log(`Contract coverage guard passed (${sampled.size}/${declared.size} operations sampled, recorded).`);
  return 0;
}

process.exit(main());