import { execFileSync, spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { afterEach, describe, expect, it } from "vitest";

const root = resolve(import.meta.dirname, "../..");
const temporaryDirectories: string[] = [];

function runGuard(script: string, args: string[], cwd: string = root) {
  return spawnSync(process.execPath, [resolve(root, "scripts", script), ...args], {
    cwd,
    encoding: "utf8",
  });
}

function temporaryDirectory(prefix: string): string {
  const directory = mkdtempSync(join(tmpdir(), prefix));
  temporaryDirectories.push(directory);
  return directory;
}

function temporaryGitRepository(): string {
  const directory = temporaryDirectory("ennote-guard-");
  execFileSync("git", ["init", "--quiet", directory]);
  return directory;
}

function commit(repository: string, message: string, files: Record<string, string>): void {
  for (const [path, content] of Object.entries(files)) {
    const target = join(repository, path);
    mkdirSync(dirname(target), { recursive: true });
    writeFileSync(target, content);
  }
  execFileSync("git", ["-C", repository, "add", "--", ...Object.keys(files)]);
  execFileSync("git", [
    "-C", repository,
    "-c", "user.name=guard",
    "-c", "user.email=guard@example.com",
    "commit", "--quiet", "-m", message,
  ]);
}

function commitMessageFile(message: string): string {
  const path = join(temporaryDirectory("ennote-message-"), "COMMIT_EDITMSG");
  writeFileSync(path, message);
  return path;
}

const lockfile = (version: string) => JSON.stringify({ version, packages: { "": { version } } });

afterEach(() => {
  while (temporaryDirectories.length > 0) {
    rmSync(temporaryDirectories.pop() as string, { recursive: true, force: true });
  }
});

describe("repository hygiene guard", () => {
  it("passes on this tree", () => {
    const result = runGuard("check-repo-hygiene.mjs", []);

    expect(result.stderr).toBe("");
    expect(result.status).toBe(0);
  });

  it("fails when a release artifact is tracked", () => {
    const repository = temporaryGitRepository();
    commit(repository, "chore: seed", {
      "package.json": JSON.stringify({ version: "1.0.0" }),
      "package-lock.json": lockfile("1.0.0"),
      "out/index.html": "<html></html>",
    });

    const result = runGuard("check-repo-hygiene.mjs", [], repository);

    expect(result.status).toBe(1);
    expect(result.stderr).toContain("out/index.html is tracked");
  });

  it("fails when a declared license has no LICENSE file", () => {
    const repository = temporaryGitRepository();
    commit(repository, "chore: seed", {
      "package.json": JSON.stringify({ version: "1.0.0", license: "MIT" }),
      "package-lock.json": lockfile("1.0.0"),
    });

    const result = runGuard("check-repo-hygiene.mjs", [], repository);

    expect(result.status).toBe(1);
    expect(result.stderr).toContain("declares MIT but no LICENSE file is tracked");
  });

  it("accepts a declared license that ships its terms", () => {
    const repository = temporaryGitRepository();
    commit(repository, "chore: seed", {
      "package.json": JSON.stringify({ version: "1.0.0", license: "MIT" }),
      "package-lock.json": lockfile("1.0.0"),
      LICENSE: "MIT License\n\nCopyright (c) 2026 seqyuan\n",
    });

    const result = runGuard("check-repo-hygiene.mjs", [], repository);

    expect(result.stderr).toBe("");
    expect(result.status).toBe(0);
  });

  it("fails when package-lock.json drifts from package.json", () => {
    const repository = temporaryGitRepository();
    commit(repository, "chore: seed", {
      "package.json": JSON.stringify({ version: "1.0.0" }),
      "package-lock.json": lockfile("0.9.0"),
    });

    const result = runGuard("check-repo-hygiene.mjs", [], repository);

    expect(result.status).toBe(1);
    expect(result.stderr).toContain("package-lock.json says 0.9.0 but package.json says 1.0.0");
  });
});

describe("loopback-only guard", () => {
  it("passes on this tree", () => {
    const result = runGuard("check-worker-loopback.mjs", []);

    expect(result.stderr).toBe("");
    expect(result.status).toBe(0);
  });
});

describe("chat-messages pairing guard", () => {
  it("fails when the projection changes without its unit test", () => {
    const repository = temporaryGitRepository();
    commit(repository, "chore: seed", { "lib/chat-messages.ts": "export const a = 1;\n" });
    commit(repository, "refactor(chat): project", { "lib/chat-messages.ts": "export const a = 2;\n" });

    const result = runGuard("check-chat-messages-pairing.mjs", ["--base=HEAD~1"], repository);

    expect(result.status).toBe(1);
    expect(result.stderr).toContain("lib/chat-messages.ts changed against HEAD~1 without");
  });

  it("passes when the projection and its unit test change together", () => {
    const repository = temporaryGitRepository();
    commit(repository, "chore: seed", { "lib/chat-messages.ts": "export const a = 1;\n" });
    commit(repository, "refactor(chat): project", {
      "lib/chat-messages.ts": "export const a = 2;\n",
      "tests/unit/chat-messages.test.ts": "it('pins identity', () => {});\n",
    });

    const result = runGuard("check-chat-messages-pairing.mjs", ["--base=HEAD~1"], repository);

    expect(result.stderr).toBe("");
    expect(result.status).toBe(0);
  });

  it("hints instead of failing when no comparison base is available", () => {
    const repository = temporaryGitRepository();
    commit(repository, "chore: seed", { "lib/chat-messages.ts": "export const a = 1;\n" });

    const result = runGuard("check-chat-messages-pairing.mjs", [], repository);

    expect(result.status).toBe(0);
    expect(result.stdout).toContain("pairing guard skipped");
  });
});

describe("Conventional Commit guard", () => {
  it("rejects a code-change type without a scope", () => {
    const result = runGuard("check-commit-message.mjs", ["--message-file", commitMessageFile("feat: add a thing\n")]);

    expect(result.status).toBe(1);
    expect(result.stderr).toContain('"feat" requires a scope');
  });

  it("rejects an unknown type", () => {
    const result = runGuard("check-commit-message.mjs", ["--message-file", commitMessageFile("update(worker): nudge\n")]);

    expect(result.status).toBe(1);
    expect(result.stderr).toContain('"update" is not one of');
  });

  it("accepts the subjects AGENTS.md spells out", () => {
    for (const header of [
      "feat(chat): encode run status as a code plus detail",
      "test(e2e): cover the offline banner",
      "ci: run Go 1.25 and require the bubblewrap isolation job",
      "chore: bump version to 0.5.0 (agent packs)",
      "fix(gate)!: reject a rebound Host header",
      "Merge branch 'main' into fix/design-review-p0-p1",
    ]) {
      const result = runGuard("check-commit-message.mjs", ["--message-file", commitMessageFile(`${header}\n`)]);

      expect(result.stderr).toBe("");
      expect(result.status).toBe(0);
    }
  });
});

describe("file-size guard", () => {
  it("passes on this tree", () => {
    const result = runGuard("check-file-sizes.mjs", []);
    expect(result.stderr).toBe("");
    expect(result.stdout).toContain("File-size guard passed");
  });

  it("fails when a component outgrows its layer budget", () => {
    const repository = temporaryGitRepository();
    // One line over the 500-line component budget, and no recorded ceiling.
    writeFileSync(join(repository, "package.json"), JSON.stringify({ name: "guard-fixture" }));
    mkdirSync(join(repository, "components"), { recursive: true });
    writeFileSync(join(repository, "components", "Big.tsx"), "x\n".repeat(501));

    const result = runGuard("check-file-sizes.mjs", [], repository);

    expect(result.status).toBe(1);
    expect(result.stderr).toContain("components/Big.tsx: 501 lines exceeds the 500-line budget");
  });

  it("fails when a recorded ceiling is exceeded or goes stale", () => {
    const repository = temporaryGitRepository();
    writeFileSync(join(repository, "package.json"), JSON.stringify({ name: "guard-fixture" }));
    mkdirSync(join(repository, "lib"), { recursive: true });
    // A generated file carries no budget: this one would be over if it did.
    writeFileSync(join(repository, "lib", "worker-api.gen.ts"), "x\n".repeat(5000));

    const result = runGuard("check-file-sizes.mjs", [], repository);

    // Nothing to police in this fixture, but the recorded ceilings must not point
    // at files that do not exist: that is how a ratchet silently stops ratcheting.
    expect(result.status).toBe(1);
    expect(result.stderr).toContain("recorded in RECORDED_CEILINGS but not found");
  });
});

function coverageFixture(operations: string[], samples: string[], record: string[]): string {
  const repository = temporaryDirectory("ennote-coverage-");
  mkdirSync(join(repository, "lib"), { recursive: true });
  writeFileSync(join(repository, "lib", "worker-api.gen.ts"),
    operations.map((operation) => `operations["${operation}"]`).join("\n"));
  const samplesDir = join(repository, "ennoworker", "internal", "api", "testdata", "contract-samples");
  mkdirSync(samplesDir, { recursive: true });
  for (const sample of samples) writeFileSync(join(samplesDir, sample), "{}");
  mkdirSync(join(repository, "scripts"), { recursive: true });
  writeFileSync(join(repository, "scripts", "contract-coverage.json"), JSON.stringify(record));
  return repository;
}

describe("contract coverage guard", () => {
  it("passes on this tree", () => {
    const result = runGuard("check-contract-coverage.mjs", []);
    expect(result.stderr).toBe("");
    expect(result.stdout).toContain("Contract coverage guard passed");
  });

  it("fails when a new sample is not recorded", () => {
    const repository = coverageFixture(["alpha"], ["alpha-200.json"], []);
    const result = runGuard("check-contract-coverage.mjs", [], repository);
    expect(result.status).toBe(1);
    expect(result.stderr).toContain("alpha: newly sampled");
  });

  it("fails when a recorded operation loses its sample", () => {
    const repository = coverageFixture(["alpha"], [], ["alpha"]);
    const result = runGuard("check-contract-coverage.mjs", [], repository);
    expect(result.status).toBe(1);
    expect(result.stderr).toContain("alpha: recorded as sampled but its sample is gone");
  });

  it("fails when a recorded operation left the contract", () => {
    const repository = coverageFixture(["beta"], ["beta-200.json"], ["alpha", "beta"]);
    const result = runGuard("check-contract-coverage.mjs", [], repository);
    expect(result.status).toBe(1);
    expect(result.stderr).toContain("alpha: recorded as sampled but the operation left the contract");
  });
});

describe("e2e flake report", () => {
  const report = {
    suites: [{
      title: "chat.spec.ts",
      suites: [{
        title: "streaming",
        specs: [
          { title: "reconnects", tests: [{ results: [{ status: "failed" }, { status: "failed" }, { status: "passed" }] }] },
          { title: "steady", tests: [{ results: [{ status: "passed" }] }] },
          { title: "broken", tests: [{ results: [{ status: "failed" }, { status: "failed" }, { status: "failed" }] }] },
        ],
      }],
    }],
  };

  it("names only the specs a retry rescued", () => {
    const directory = temporaryDirectory("ennote-flakes-");
    const path = join(directory, "results.json");
    writeFileSync(path, JSON.stringify(report));
    const result = spawnSync(process.execPath, [resolve(root, "scripts/report-e2e-flakes.mjs"), path], { encoding: "utf8" });
    expect(result.status).toBe(0);
    expect(result.stdout).toContain("1 spec(s) passed only after a retry");
    expect(result.stdout).toContain("chat.spec.ts › streaming › reconnects (passed on attempt 3)");
    expect(result.stdout).not.toContain("steady");
    expect(result.stdout).not.toContain("broken");
  });

  it("stays quiet when the report is missing", () => {
    const result = spawnSync(process.execPath, [resolve(root, "scripts/report-e2e-flakes.mjs"), "/nonexistent/results.json"], { encoding: "utf8" });
    expect(result.status).toBe(0);
    expect(result.stdout).toContain("nothing to report");
  });
});

// The contract samples are generated FROM the recorded JSON the Go tests produce,
// and nothing else in `npm test` reads them. A sample regenerated by the Go half
// while the TS half is left stale passes locally and fails in CI, which is exactly
// what happened once: the file is a generated artifact, so it gets a guard next to
// the other generated ones.
describe("contract samples", () => {
  it("are current with the recorded JSON", () => {
    const result = spawnSync(process.execPath, [resolve(root, "scripts/generate-contract-samples.mjs"), "--check"], {
      cwd: root,
      encoding: "utf8",
    });
    expect(result.stderr).toBe("");
    expect(result.status).toBe(0);
    expect(result.stdout).toContain("current");
  });
});

describe("error-code inventory", () => {
  it("matches the sources", () => {
    const result = spawnSync(process.execPath, [resolve(root, "scripts/generate-error-codes.mjs"), "--check"], {
      cwd: root,
      encoding: "utf8",
    });
    expect(result.stderr).toBe("");
    expect(result.stdout).toContain("Error-code inventory is current");
  });

  it("fails when a new code is emitted without regenerating the list", () => {
    const repository = temporaryGitRepository();
    mkdirSync(join(repository, "ennoworker", "internal", "api"), { recursive: true });
    mkdirSync(join(repository, "contracts"), { recursive: true });
    writeFileSync(join(repository, "contracts", "error-codes.txt"), "# stale\n");
    writeFileSync(join(repository, "ennoworker/internal/api/x.go"),
      'package api\n\nfunc a() { writeError(w, r, http.StatusBadRequest, "brand_new_code", "m", true) }\n');

    const result = spawnSync(process.execPath, [resolve(root, "scripts/generate-error-codes.mjs"), "--check"], {
      cwd: repository,
      encoding: "utf8",
    });

    expect(result.status).toBe(1);
    expect(result.stderr).toContain("out of date");
  });
});

describe("hardcoded copy guard", () => {
  function copyFixture(libSource: string): string {
    const repository = temporaryDirectory("ennote-copy-");
    for (const dir of ["components", "app", "hooks", "lib"]) {
      mkdirSync(join(repository, dir), { recursive: true });
    }
    mkdirSync(join(repository, "scripts"), { recursive: true });
    writeFileSync(join(repository, "scripts", "hardcoded-copy-allowlist.json"), "{}\n");
    writeFileSync(join(repository, "lib", "sample.ts"), libSource);
    return repository;
  }

  it("passes on this tree", () => {
    const result = runGuard("check-hardcoded-copy.mjs", []);
    expect(result.status).toBe(0);
  });

  it("leaves comparison operands alone so t() cannot rewrite logic", () => {
    const repository = copyFixture(
      'export function classify(err: string): string {\n' +
      '  if (err === "Not found") return "missing";\n' +
      '  switch (err) {\n' +
      '    case "Ready to go":\n' +
      '      return "ready";\n' +
      '  }\n' +
      '  return "other";\n' +
      '}\n',
    );
    const result = runGuard("check-hardcoded-copy.mjs", [], repository);
    expect(result.status).toBe(0);
  });

  it("still flags a prose literal thrown at the reader", () => {
    const repository = copyFixture('export function fail(): never {\n  throw new Error("Something went wrong.");\n}\n');
    const result = runGuard("check-hardcoded-copy.mjs", [], repository);
    expect(result.status).toBe(1);
    expect(result.stderr).toContain("Something went wrong.");
  });
});
