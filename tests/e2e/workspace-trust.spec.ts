import { mkdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { createServer, type Server } from "node:http";
import { homedir } from "node:os";
import { join } from "node:path";
import { createHash } from "node:crypto";
import { expect, test, type APIRequestContext } from "@playwright/test";

test.describe.configure({ mode: "serial" });

// Package-A acceptance on the live Worker: the runtime-home overlap guard at
// project creation (A2), the trust-pinned workspace config digest (A3b), and
// the ask default for an unspecified tool policy (A4). Trust is granted the
// only way the Worker supports today — an operator writing the trust file
// under ENNOTE_HOME — so this spec needs that directory to be reachable from
// the test process (same machine, known ENNOTE_HOME).

const ENNOTE_HOME = process.env.ENNOTE_HOME ?? join(homedir(), ".ennote");
const TRUST_PATH = join(ENNOTE_HOME, "trusted-workspaces.json");

type ScriptedProvider = { baseURL: string; close: () => Promise<void> };

/** Plain-text SSE answers; every turn gets one completion, then a stop. */
function startScriptedProvider(text: string): Promise<ScriptedProvider> {
  const server: Server = createServer((req, res) => {
    if (!(req.url ?? "").includes("/chat/completions")) {
      res.writeHead(404);
      res.end();
      return;
    }
    req.on("data", () => {});
    req.on("end", () => {
      res.writeHead(200, { "Content-Type": "text/event-stream" });
      res.write(`data: {"id":"e2e","model":"e2e-echo","choices":[{"delta":{"content":${JSON.stringify(text)}},"finish_reason":null}]}\n\n`);
      res.write('data: {"id":"e2e","model":"e2e-echo","choices":[{"delta":{},"finish_reason":"stop"}]}\n\n');
      res.write("data: [DONE]\n\n");
      res.end();
    });
  });
  return new Promise((resolve, reject) => {
    server.listen(0, "127.0.0.1", () => {
      const address = server.address();
      if (!address || typeof address === "string") {
        reject(new Error("scripted provider did not bind a port"));
        return;
      }
      resolve({
        baseURL: `http://127.0.0.1:${address.port}/v1`,
        close: () => new Promise((done) => server.close(() => done())),
      });
    });
  });
}

type WorkerMethod = "get" | "post" | "delete";

async function workerFetch(request: APIRequestContext, origin: string, method: WorkerMethod, path: string, body?: unknown) {
  return request.fetch(`/api/worker${path}`, {
    method: method.toUpperCase(),
    headers: { Origin: origin, Accept: "application/json" },
    ...(body === undefined ? {} : { data: body }),
  });
}

async function workerApi<T>(request: APIRequestContext, origin: string, method: WorkerMethod, path: string, body?: unknown): Promise<T> {
  const response = await workerFetch(request, origin, method, path, body);
  if (response.status() === 204) return undefined as T;
  const json = await response.json() as { data?: T; error?: { code?: string; message?: string } };
  expect(response.ok(), `${method.toUpperCase()} ${path} ${response.status()}: ${JSON.stringify(json)}`).toBeTruthy();
  return json.data as T;
}

type RuntimeInfo = { instanceId: string; version: string; sandbox: string; degraded: boolean; runtimeHome: string };

/**
 * This suite grants trust by writing the trust file under ENNOTE_HOME, so it
 * only works when the test process and the Worker share that directory. The
 * Worker reports the home its project guard actually uses; comparing the two
 * turns a confusing 201-instead-of-400 further down into one explicit error.
 */
async function assertSharedRuntimeHome(request: APIRequestContext, origin: string): Promise<void> {
  const runtime = await workerApi<RuntimeInfo>(request, origin, "get", "/v1/runtime");
  expect(
    runtime.runtimeHome.replace(/\/+$/, ""),
    `workspace-trust.spec needs the test process ENNOTE_HOME (${ENNOTE_HOME}) to equal the Worker's runtime home; start the gate with the same ENNOTE_HOME`,
  ).toBe(ENNOTE_HOME.replace(/\/+$/, ""));
}

async function ignoreFailure(action: () => Promise<unknown>): Promise<void> {
  try {
    await action();
  } catch {
    // Cleanup only.
  }
}

/**
 * The trust pin is sha256 over Go's canonical JSON (json.Marshal of the
 * parsed document: object keys sorted, compact). Reproduced here for the
 * ASCII-only configs this spec writes; Go HTML-escapes <, >, & and the
 * configs must stay free of them.
 */
function canonicalDigest(config: unknown): string {
  const sortKeys = (value: unknown): unknown => {
    if (Array.isArray(value)) return value.map(sortKeys);
    if (value !== null && typeof value === "object") {
      return Object.fromEntries(
        Object.entries(value as Record<string, unknown>)
          .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
          .map(([key, item]) => [key, sortKeys(item)]),
      );
    }
    return value;
  };
  return createHash("sha256").update(JSON.stringify(sortKeys(config))).digest("hex");
}

type TrustRecord = { workspaceId: string; canonicalRoot: string; trustedAt: string; approvedConfigDigest?: string };

function readTrustRecords(): TrustRecord[] {
  try {
    return JSON.parse(readFileSync(TRUST_PATH, "utf8")) as TrustRecord[];
  } catch {
    return [];
  }
}

function writeTrustRecords(records: TrustRecord[]): void {
  mkdirSync(ENNOTE_HOME, { recursive: true });
  const tmp = `${TRUST_PATH}.e2e-tmp`;
  writeFileSync(tmp, `${JSON.stringify(records, null, 2)}\n`, { mode: 0o600 });
  renameSync(tmp, TRUST_PATH);
}

function writeWorkspaceConfig(workspace: string, config: unknown): void {
  mkdirSync(join(workspace, ".ennote"), { recursive: true });
  writeFileSync(join(workspace, ".ennote", "config.json"), JSON.stringify(config, null, 2));
}

type AgentRun = { id: string; status: string; errorCode?: string; errorMessage?: string; effectiveConfig?: { toolPolicy?: { id?: string }; workspaceSecurity?: { trusted?: boolean } } };

async function submitAndSettle(request: APIRequestContext, origin: string, sessionID: string, text: string): Promise<AgentRun> {
  const submission = await workerApi<{ run: AgentRun }>(request, origin, "post", `/v1/sessions/${sessionID}/turns`, { text });
  const deadline = Date.now() + 30_000;
  let run = await workerApi<AgentRun>(request, origin, "get", `/v1/runs/${submission.run.id}`);
  while (!["succeeded", "failed", "cancelled", "interrupted"].includes(run.status) && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 300));
    run = await workerApi<AgentRun>(request, origin, "get", `/v1/runs/${submission.run.id}`);
  }
  return run;
}

test("project creation refuses a workspace root that overlaps the Ennote runtime home", async ({ page, request }) => {
  await page.goto("/");
  const origin = new URL(page.url()).origin;
  await assertSharedRuntimeHome(request, origin);
  const listing = await workerApi<{ roots: string[] }>(request, origin, "get", "/v1/host/directories");
  const home = listing.roots[0];
  // The guard only fires for a root that passes host confinement first, so
  // the case is expressible only when ENNOTE_HOME lives under a reported root.
  test.skip(!ENNOTE_HOME.startsWith(`${home}/`), "ENNOTE_HOME is outside the reported host roots");


  for (const hostPath of [home, ENNOTE_HOME]) {
    const response = await workerFetch(request, origin, "post", "/v1/projects", {
      name: `E2E overlap ${Date.now()}`, hostPath,
    });
    expect(response.status(), `hostPath=${hostPath}`).toBe(400);
    const json = await response.json() as { error?: { code?: string } };
    expect(json.error?.code, `hostPath=${hostPath}`).toBe("host_directory_contains_runtime");
  }
});

test("a trusted workspace runs only the config pinned at trust-grant time", async ({ page, request }) => {
  test.setTimeout(120_000);
  const stamp = `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
  const provider = await startScriptedProvider("pong from the pinned workspace");
  const originalTrust = readTrustRecords();
  let origin = "";
  let workspace: string | null = null;
  let projectID: string | null = null;
  let modelID: string | null = null;
  let providerID: string | null = null;
  const grantTrust = (workspaceID: string, canonicalRoot: string, digest: string) => {
    const others = readTrustRecords().filter((record) => record.workspaceId !== workspaceID);
    writeTrustRecords([...others, {
      workspaceId: workspaceID, canonicalRoot, trustedAt: new Date().toISOString(),
      ...(digest === "" ? {} : { approvedConfigDigest: digest }),
    }]);
  };
  try {
    await page.goto("/");
    origin = new URL(page.url()).origin;
    await assertSharedRuntimeHome(request, origin);
    const createdProvider = await workerApi<{ id: string }>(request, origin, "post", "/v1/provider-profiles", {
      name: `E2E Trust ${stamp}`, key: `e2e-trust-${stamp}`, providerType: "openai-compatible",
      baseUrl: provider.baseURL, apiKey: "e2e-key",
    });
    providerID = createdProvider.id;
    const model = await workerApi<{ id: string }>(request, origin, "post", "/v1/model-profiles", {
      providerId: createdProvider.id, modelName: "e2e-echo", displayName: `E2E Trust Echo ${stamp}`,
      contextWindow: 8000, maxOutputTokens: 256, supportsToolUse: true,
      thinkingDialect: "none", supportedThinkingEfforts: ["default"], isDefault: true,
    });
    modelID = model.id;
    const listing = await workerApi<{ roots: string[] }>(request, origin, "get", "/v1/host/directories");
    workspace = (await workerApi<{ path: string }>(request, origin, "post", "/v1/host/directories", {
      path: listing.roots[0], name: `ennote-e2e-trust-ws-${stamp}`,
    })).path;
    const created = await workerApi<{ project: { id: string } }>(request, origin, "post", "/v1/projects", {
      name: `E2E trust project ${stamp}`, hostPath: workspace,
    });
    projectID = created.project.id;
    const ws = await workerApi<{ id: string; hostPath: string }>(request, origin, "get", `/v1/projects/${projectID}/workspace`);
    const canonicalRoot = ws.hostPath;
    const session = await workerApi<{ id: string }>(request, origin, "post", `/v1/projects/${projectID}/sessions`, {
      title: `E2E trust session ${stamp}`, defaultModelProfileId: model.id,
    });

    const config = { toolPolicyHooks: [{ kind: "deny", code: "e2e_block_rm", reason: "e2e", when: { toolName: "bash", commandContains: "rm -rf" } }] };

    // Untrusted control: the workspace config exists but no trust record does,
    // so the workspace layer is ignored and the turn runs normally.
    writeWorkspaceConfig(workspace, config);
    let run = await submitAndSettle(request, origin, session.id, "ping untrusted");
    expect(run.status, JSON.stringify(run)).toBe("succeeded");
    // A4: no toolPolicyProfileId was requested, so the frozen default is ask.
    expect(run.effectiveConfig?.toolPolicy?.id).toBe("builtin-tool-ask-v1");

    // Grant trust pinning the config that is present now: the turn still runs.
    grantTrust(ws.id, canonicalRoot, canonicalDigest(config));
    run = await submitAndSettle(request, origin, session.id, "ping pinned");
    expect(run.status, JSON.stringify(run)).toBe("succeeded");
    expect(run.effectiveConfig?.workspaceSecurity?.trusted, "the grant must actually be seen").toBe(true);

    // Rewrite the config after the grant: the run must fail closed.
    const changed = { toolPolicyHooks: [{ kind: "deny", code: "e2e_other", reason: "e2e", when: { toolName: "bash", commandContains: "curl" } }] };
    writeWorkspaceConfig(workspace, changed);
    run = await submitAndSettle(request, origin, session.id, "ping changed");
    expect(run.status, JSON.stringify(run)).toBe("failed");
    expect(run.errorCode).toBe("workspace_config_changed");

    // Re-granting trust approves the new content.
    grantTrust(ws.id, canonicalRoot, canonicalDigest(changed));
    run = await submitAndSettle(request, origin, session.id, "ping reapproved");
    expect(run.status, JSON.stringify(run)).toBe("succeeded");

    // A legacy record (no pinned digest) approves no config at all.
    grantTrust(ws.id, canonicalRoot, "");
    run = await submitAndSettle(request, origin, session.id, "ping legacy");
    expect(run.status, JSON.stringify(run)).toBe("failed");
    expect(run.errorCode).toBe("workspace_config_changed");
  } finally {
    await provider.close();
    writeTrustRecords(originalTrust);
    if (projectID !== null) await ignoreFailure(() => workerApi(request, origin, "delete", `/v1/projects/${projectID}`));
    if (modelID !== null) await ignoreFailure(() => workerApi(request, origin, "delete", `/v1/model-profiles/${modelID}`));
    if (providerID !== null) await ignoreFailure(() => workerApi(request, origin, "delete", `/v1/provider-profiles/${providerID}`));
    if (workspace !== null) rmSync(workspace, { recursive: true, force: true });
  }
});

test("the trust endpoint re-approves a drifted or legacy workspace config", async ({ page, request }) => {
  test.setTimeout(120_000);
  const stamp = `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
  const provider = await startScriptedProvider("pong from the re-approved workspace");
  const originalTrust = readTrustRecords();
  let origin = "";
  let workspace: string | null = null;
  let projectID: string | null = null;
  let modelID: string | null = null;
  let providerID: string | null = null;
  type TrustAnswer = { workspaceId: string; canonicalRoot: string; approvedConfigDigest: string };
  const approve = () => workerApi<TrustAnswer>(request, origin, "post", `/v1/projects/${projectID}/workspace/trust`);
  try {
    await page.goto("/");
    origin = new URL(page.url()).origin;
    await assertSharedRuntimeHome(request, origin);
    const createdProvider = await workerApi<{ id: string }>(request, origin, "post", "/v1/provider-profiles", {
      name: `E2E Trust API ${stamp}`, key: `e2e-trust-api-${stamp}`, providerType: "openai-compatible",
      baseUrl: provider.baseURL, apiKey: "e2e-key",
    });
    providerID = createdProvider.id;
    const model = await workerApi<{ id: string }>(request, origin, "post", "/v1/model-profiles", {
      providerId: createdProvider.id, modelName: "e2e-echo", displayName: `E2E Trust API Echo ${stamp}`,
      contextWindow: 8000, maxOutputTokens: 256, supportsToolUse: true,
      thinkingDialect: "none", supportedThinkingEfforts: ["default"], isDefault: true,
    });
    modelID = model.id;
    const listing = await workerApi<{ roots: string[] }>(request, origin, "get", "/v1/host/directories");
    workspace = (await workerApi<{ path: string }>(request, origin, "post", "/v1/host/directories", {
      path: listing.roots[0], name: `ennote-e2e-trust-api-ws-${stamp}`,
    })).path;
    const created = await workerApi<{ project: { id: string } }>(request, origin, "post", "/v1/projects", {
      name: `E2E trust API project ${stamp}`, hostPath: workspace,
    });
    projectID = created.project.id;
    const ws = await workerApi<{ id: string; hostPath: string }>(request, origin, "get", `/v1/projects/${projectID}/workspace`);
    const session = await workerApi<{ id: string }>(request, origin, "post", `/v1/projects/${projectID}/sessions`, {
      title: `E2E trust API session ${stamp}`, defaultModelProfileId: model.id,
    });

    const config = { toolPolicyHooks: [{ kind: "deny", code: "e2e_api_block", reason: "e2e", when: { toolName: "bash", commandContains: "rm -rf" } }] };
    writeWorkspaceConfig(workspace, config);

    // The endpoint grants trust and echoes the digest it pinned: no hand-editing
    // the trust file, no recomputing the hash by hand.
    const granted = await approve();
    expect(granted.workspaceId).toBe(ws.id);
    expect(granted.approvedConfigDigest).toBe(canonicalDigest(config));
    let run = await submitAndSettle(request, origin, session.id, "ping granted");
    expect(run.status, JSON.stringify(run)).toBe("succeeded");
    expect(run.effectiveConfig?.workspaceSecurity?.trusted).toBe(true);

    // Drift fails closed, and the same endpoint is the recovery.
    const changed = { toolPolicyHooks: [{ kind: "deny", code: "e2e_api_other", reason: "e2e", when: { toolName: "bash", commandContains: "curl" } }] };
    writeWorkspaceConfig(workspace, changed);
    run = await submitAndSettle(request, origin, session.id, "ping drifted");
    expect(run.status, JSON.stringify(run)).toBe("failed");
    expect(run.errorCode).toBe("workspace_config_changed");
    const reapproved = await approve();
    expect(reapproved.approvedConfigDigest).toBe(canonicalDigest(changed));
    run = await submitAndSettle(request, origin, session.id, "ping re-approved");
    expect(run.status, JSON.stringify(run)).toBe("succeeded");

    // A legacy record (no pinned digest) approves no config; the endpoint
    // re-pins it through the same action, so an upgraded workspace recovers.
    const others = readTrustRecords().filter((record) => record.workspaceId !== ws.id);
    writeTrustRecords([...others, { workspaceId: ws.id, canonicalRoot: ws.hostPath, trustedAt: new Date().toISOString() }]);
    run = await submitAndSettle(request, origin, session.id, "ping legacy");
    expect(run.status, JSON.stringify(run)).toBe("failed");
    expect(run.errorCode).toBe("workspace_config_changed");
    const repinned = await approve();
    expect(repinned.approvedConfigDigest).toBe(canonicalDigest(changed));
    run = await submitAndSettle(request, origin, session.id, "ping legacy re-pinned");
    expect(run.status, JSON.stringify(run)).toBe("succeeded");
  } finally {
    await provider.close();
    writeTrustRecords(originalTrust);
    if (projectID !== null) await ignoreFailure(() => workerApi(request, origin, "delete", `/v1/projects/${projectID}`));
    if (modelID !== null) await ignoreFailure(() => workerApi(request, origin, "delete", `/v1/model-profiles/${modelID}`));
    if (providerID !== null) await ignoreFailure(() => workerApi(request, origin, "delete", `/v1/provider-profiles/${providerID}`));
    if (workspace !== null) rmSync(workspace, { recursive: true, force: true });
  }
});