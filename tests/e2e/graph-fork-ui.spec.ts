import { rmSync } from "node:fs";
import { createServer, type Server } from "node:http";
import { dirname } from "node:path";
import { expect, test, type APIRequestContext, type Page } from "@playwright/test";
import { openSession } from "./harness";

test.describe.configure({ mode: "serial" });

// The fork panel's contract is informed consent: a fork spends as soon as it is
// created, so the UI must show which tasks re-run BEFORE the confirm button
// exists. These tests drive the real panel against the live Worker — preview,
// read the report, confirm — and count provider calls to prove the carried
// ancestor was not re-dispatched.

const MARKER = "graph-fork-ui-e2e";

type ScriptedReply = { toolCalls: { name: string; arguments: Record<string, unknown> }[] } | { text: string };

type ScriptedProvider = {
  baseURL: string;
  requests: Record<string, unknown>[];
  close: () => Promise<void>;
};

function completionFrame(delta: Record<string, unknown>, finishReason: string | null) {
  return { id: "e2e", model: "e2e-echo", choices: [{ delta, finish_reason: finishReason }] };
}

function frames(reply: ScriptedReply) {
  if ("text" in reply) {
    return [completionFrame({ content: reply.text }, null), completionFrame({}, "stop")];
  }
  const toolCalls = reply.toolCalls.map((call, index) => ({
    index,
    id: `call_e2e_${index}`,
    type: "function",
    function: { name: call.name, arguments: JSON.stringify(call.arguments) },
  }));
  return [completionFrame({ tool_calls: toolCalls }, null), completionFrame({}, "tool_calls")];
}

function startScriptedProvider(script: ScriptedReply[]): Promise<ScriptedProvider> {
  const requests: Record<string, unknown>[] = [];
  const server: Server = createServer((req, res) => {
    if (!(req.url ?? "").includes("/chat/completions")) {
      res.writeHead(404);
      res.end();
      return;
    }
    const chunks: Buffer[] = [];
    req.on("data", (chunk: Buffer) => chunks.push(chunk));
    req.on("end", () => {
      const body = Buffer.concat(chunks).toString("utf8");
      try {
        requests.push(JSON.parse(body) as Record<string, unknown>);
      } catch {
        requests.push({ malformedBody: body });
      }
      const reply: ScriptedReply = script[requests.length - 1] ?? { text: "e2e turn complete" };
      res.writeHead(200, { "Content-Type": "text/event-stream" });
      for (const frame of frames(reply)) res.write(`data: ${JSON.stringify(frame)}\n\n`);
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
        requests,
        close: () => new Promise((done) => server.close(() => done())),
      });
    });
  });
}

type WorkerMethod = "get" | "post" | "put" | "patch" | "delete";

async function workerApi<T>(
  request: APIRequestContext, origin: string, method: WorkerMethod, path: string, body?: unknown,
): Promise<T> {
  const response = await request.fetch(`/api/worker${path}`, {
    method: method.toUpperCase(),
    headers: { Origin: origin, Accept: "application/json" },
    ...(body === undefined ? {} : { data: body }),
  });
  if (response.status() === 204) return undefined as T;
  const json = await response.json() as { data?: T; error?: { code?: string; message?: string } };
  expect(response.ok(), `${method.toUpperCase()} ${path} ${response.status()}: ${JSON.stringify(json)}`).toBeTruthy();
  return json.data as T;
}

async function ignoreFailure(action: () => Promise<unknown>): Promise<void> {
  try {
    await action();
  } catch {
    // Cleanup only. The assertion that matters already ran.
  }
}

type RunDetail = {
  run: {
    runId: string;
    state: string;
    flowVersionId: string;
    totalTokensUsed: number;
    forkedFromRunId?: string;
    forkedFromTask?: string;
    forkReplayed?: boolean;
  };
  nodes: { handle: string; terminalState: string; childRunId?: string }[];
};

const TERMINAL_FLOW_STATES = new Set(["completed", "failed", "cancelled", "convergence_exceeded", "budget_exceeded"]);

function describeRun(detail: RunDetail): string {
  return JSON.stringify({
    run: { state: detail.run.state, flowVersionId: detail.run.flowVersionId },
    nodes: detail.nodes.map((node) => ({ handle: node.handle, terminalState: node.terminalState })),
  });
}

const submitResult = (source: string): ScriptedReply => ({
  toolCalls: [{
    name: "submit_result",
    arguments: { status: "completed", summary: "E2E fork UI marker.", payload: { marker: MARKER, source } },
  }],
});

function localHero(handle: string, providerKey: string, stamp: string) {
  return {
    schemaVersion: 1, handle, name: `E2E Hero ${handle} ${stamp}`,
    description: "Deterministic Hero for the fork UI guard", positioning: "",
    icon: "bot", color: "neutral",
    model: { ref: `${providerKey}/e2e-echo`, thinkingEffort: "default", fallbacks: [] },
    skills: [], authority: "read_only", permissionCeiling: "auto", allowedTools: ["read"],
    context: { defaultMode: "task_only", allowedModes: ["task_only"], ownExecutionContinuity: "none" },
    delegation: {
      admission: "auto_within_budget", allowedCallerKinds: ["host"], allowedStrategies: ["single"],
      maxInvocationsPerParentRun: 4, maxConcurrentInstances: 4,
      budgetCeiling: {
        maxModelCalls: 4, maxToolCalls: 4, maxTotalTokens: 20000,
        maxOutputTokens: 2000, maxCostUsdMicros: 0, maxWallTimeMs: 60000,
      },
    },
    outputContract: "text-v1", maxLoopIterations: 4, prompt: "Submit one structured result.",
  };
}

/** The panel lives in the expanded run card of the Run Monitor channel. */
async function openForkPanel(page: Page, projectId: string, sessionId: string) {
  await openSession(page, { projectId, sessionId });
  await page.getByTitle("Show panel").click();
  await page.getByRole("tab", { name: "Run Monitor" }).click();
  const panel = page.getByTestId("graph-fork-panel");
  await expect(panel).toBeVisible();
  return panel;
}

test("the fork panel previews and confirms a same-revision fork", async ({ page, request }) => {
  test.setTimeout(180_000);
  const stamp = `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
  const graphID = `e2e-fork-ui-${stamp}`;
  const providerKey = `e2e-fork-ui-local-${stamp}`;
  // produce, review, then the fork's review. A fourth call would mean the
  // carried produce ancestor was wrongly re-dispatched.
  const provider = await startScriptedProvider([
    submitResult("produce"), submitResult("review"), submitResult("fork-review"),
  ]);
  let origin = "";
  let workspace: string | null = null;
  let graphPath: string | null = null;
  let projectID: string | null = null;
  let modelID: string | null = null;
  let providerID: string | null = null;
  try {
    await page.goto("/");
    origin = new URL(page.url()).origin;

    const createdProvider = await workerApi<{ id: string }>(request, origin, "post", "/v1/provider-profiles", {
      name: `E2E Fork UI ${stamp}`, key: providerKey, providerType: "openai-compatible",
      baseUrl: provider.baseURL, apiKey: "e2e-key",
    });
    providerID = createdProvider.id;
    const model = await workerApi<{ id: string }>(request, origin, "post", "/v1/model-profiles", {
      providerId: createdProvider.id, modelName: "e2e-echo", displayName: `E2E Fork UI Echo ${stamp}`,
      contextWindow: 8000, maxOutputTokens: 256, supportsToolUse: true,
      thinkingDialect: "none", supportedThinkingEfforts: ["default"], isDefault: true,
    });
    modelID = model.id;
    const listing = await workerApi<{ roots: string[] }>(request, origin, "get", "/v1/host/directories");
    workspace = (await workerApi<{ path: string }>(request, origin, "post", "/v1/host/directories", {
      path: listing.roots[0], name: `ennote-e2e-fork-ui-ws-${stamp}`,
    })).path;
    const created = await workerApi<{ project: { id: string } }>(request, origin, "post", "/v1/projects", {
      name: `E2E fork UI project ${stamp}`, hostPath: workspace,
    });
    projectID = created.project.id;
    const session = await workerApi<{ id: string }>(
      request, origin, "post", `/v1/projects/${projectID}/sessions`,
      { title: `E2E fork UI session ${stamp}`, defaultModelProfileId: model.id },
    );

    const graph = await workerApi<{ id: string; digest: string; path: string }>(
      request, origin, "post", "/v1/graphs", { id: graphID, name: `E2E fork UI graph ${stamp}` },
    );
    graphPath = graph.path;
    const produce = await workerApi<{ digest: string }>(request, origin, "patch", `/v1/graphs/${graphID}`, {
      expectedDigest: graph.digest,
      task: { id: "produce", value: { hero: "local/e2e-hero", goal: "Produce the marker.", budget: { tokens: 4000 } } },
      localHero: localHero("e2e-hero", providerKey, stamp),
    });
    await workerApi(request, origin, "patch", `/v1/graphs/${graphID}`, {
      expectedDigest: produce.digest,
      task: {
        id: "review",
        value: { hero: "local/e2e-hero", goal: "Review the marker.", budget: { tokens: 4000 }, depends: ["produce"] },
      },
    });
    const revision = await workerApi<{ version: number }>(request, origin, "post", `/v1/graphs/${graphID}/publish`);
    expect(revision.version).toBe(1);
    await workerApi(request, origin, "put", `/v1/projects/${projectID}/graph-bindings/${graphID}`, {
      enabled: true, revision: "v000001",
    });
    const started = await workerApi<{ runId: string }>(
      request, origin, "post", `/v1/graphs/${graphID}/runs`, { sessionId: session.id },
    );
    const readRun = (runId: string) => workerApi<RunDetail>(
      request, origin, "get", `/v1/sessions/${session.id}/graph-runs/${runId}`,
    );
    const waitTerminal = async (runId: string) => {
      let detail = await readRun(runId);
      const deadline = Date.now() + 60_000;
      while (!TERMINAL_FLOW_STATES.has(detail.run.state) && Date.now() < deadline) {
        await new Promise((resolve) => setTimeout(resolve, 500));
        detail = await readRun(runId);
      }
      expect(TERMINAL_FLOW_STATES.has(detail.run.state), `Run did not settle: ${describeRun(detail)}`).toBeTruthy();
      return detail;
    };
    const source = await waitTerminal(started.runId);
    expect(source.run.state, describeRun(source)).toBe("completed");
    expect(provider.requests).toHaveLength(2);

    // The panel offers the preview, not the fork: nothing is spent yet.
    const panel = await openForkPanel(page, projectID, session.id);
    await expect(panel.getByRole("button", { name: "Confirm fork" })).toHaveCount(0);
    await panel.getByLabel("Replay from task").selectOption("review");
    await panel.getByRole("button", { name: "Preview" }).click();

    const report = page.getByTestId("graph-fork-report");
    await expect(report).toBeVisible();
    await expect(report).toContainText("1 completed task(s) kept");
    await expect(report.locator(".graph-fork-handles")).toHaveText("produce");
    const rerun = report.locator("li").filter({ hasText: "review" });
    await expect(rerun).toContainText("replayed from fromTask");
    await expect(report).toContainText("Nothing is spent until you confirm.");

    await report.getByRole("button", { name: "Confirm fork" }).click();

    // The fork appears in the session's run list and settles; only review re-ran.
    const deadline = Date.now() + 30_000;
    let forkedRunId = "";
    while (!forkedRunId && Date.now() < deadline) {
      const runs = await workerApi<{ runId: string }[]>(
        request, origin, "get", `/v1/sessions/${session.id}/graph-runs`,
      );
      forkedRunId = runs.find((run) => run.runId !== started.runId)?.runId ?? "";
      if (!forkedRunId) await new Promise((resolve) => setTimeout(resolve, 300));
    }
    expect(forkedRunId, "fork run never appeared in the session's run list").not.toBe("");
    const fork = await waitTerminal(forkedRunId);
    expect(fork.run.state, describeRun(fork)).toBe("completed");
    expect(fork.run.flowVersionId).toBe(`${graphID}@v000001`);
    expect(fork.run.forkedFromRunId).toBe(started.runId);
    expect(fork.run.forkedFromTask).toBe("review");
    expect(provider.requests).toHaveLength(3);

    const sourceAfter = await readRun(started.runId);
    expect(sourceAfter.run.state).toBe("completed");
    expect(sourceAfter.run.totalTokensUsed).toBe(source.run.totalTokensUsed);
  } finally {
    await provider.close();
    if (projectID !== null) await ignoreFailure(() => workerApi(request, origin, "delete", `/v1/projects/${projectID}`));
    if (modelID !== null) await ignoreFailure(() => workerApi(request, origin, "delete", `/v1/model-profiles/${modelID}`));
    if (providerID !== null) await ignoreFailure(() => workerApi(request, origin, "delete", `/v1/provider-profiles/${providerID}`));
    if (graphPath !== null) rmSync(dirname(graphPath), { recursive: true, force: true });
    if (workspace !== null) rmSync(workspace, { recursive: true, force: true });
  }
});

test("the fork panel previews an identity-gated fork onto a newer revision", async ({ page, request }) => {
  test.setTimeout(180_000);
  const stamp = `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
  const graphID = `e2e-fork-rev-${stamp}`;
  const keyA = `e2e-fork-rev-a-${stamp}`;
  const keyB = `e2e-fork-rev-b-${stamp}`;
  const keyC = `e2e-fork-rev-c-${stamp}`;
  const keyD = `e2e-fork-rev-d-${stamp}`;
  // produce (A) -> transform (B) -> review (C). v2 switches transform's Hero to
  // D, so the fork from review carries produce, re-runs transform under the new
  // model, and replays review. A second A call would mean the carried ancestor
  // was re-dispatched; a missing D call would mean the identity change was ignored.
  const providerA = await startScriptedProvider([submitResult("produce")]);
  const providerB = await startScriptedProvider([submitResult("transform-v1")]);
  const providerC = await startScriptedProvider([submitResult("review-v1"), submitResult("review-v2")]);
  const providerD = await startScriptedProvider([submitResult("transform-v2")]);
  let origin = "";
  let workspace: string | null = null;
  let graphPath: string | null = null;
  let projectID: string | null = null;
  const modelIDs: string[] = [];
  const providerIDs: string[] = [];
  try {
    await page.goto("/");
    origin = new URL(page.url()).origin;

    const modelFor = async (key: string, provider: ScriptedProvider, label: string) => {
      const createdProvider = await workerApi<{ id: string }>(request, origin, "post", "/v1/provider-profiles", {
        name: `E2E Fork Rev ${label} ${stamp}`, key, providerType: "openai-compatible",
        baseUrl: provider.baseURL, apiKey: "e2e-key",
      });
      providerIDs.push(createdProvider.id);
      const model = await workerApi<{ id: string }>(request, origin, "post", "/v1/model-profiles", {
        providerId: createdProvider.id, modelName: "e2e-echo", displayName: `E2E Fork Rev Echo ${label} ${stamp}`,
        contextWindow: 8000, maxOutputTokens: 256, supportsToolUse: true,
        thinkingDialect: "none", supportedThinkingEfforts: ["default"], isDefault: label === "A",
      });
      modelIDs.push(model.id);
      return model;
    };
    const modelA = await modelFor(keyA, providerA, "A");
    await modelFor(keyB, providerB, "B");
    await modelFor(keyC, providerC, "C");
    await modelFor(keyD, providerD, "D");

    const listing = await workerApi<{ roots: string[] }>(request, origin, "get", "/v1/host/directories");
    workspace = (await workerApi<{ path: string }>(request, origin, "post", "/v1/host/directories", {
      path: listing.roots[0], name: `ennote-e2e-fork-rev-ws-${stamp}`,
    })).path;
    const created = await workerApi<{ project: { id: string } }>(request, origin, "post", "/v1/projects", {
      name: `E2E fork rev project ${stamp}`, hostPath: workspace,
    });
    projectID = created.project.id;
    const session = await workerApi<{ id: string }>(
      request, origin, "post", `/v1/projects/${projectID}/sessions`,
      { title: `E2E fork rev session ${stamp}`, defaultModelProfileId: modelA.id },
    );

    const graph = await workerApi<{ id: string; digest: string; path: string }>(
      request, origin, "post", "/v1/graphs", { id: graphID, name: `E2E fork rev graph ${stamp}` },
    );
    graphPath = graph.path;
    // Three Heroes so changing the middle one leaves the first task's identity
    // intact: the fork carries produce, re-runs transform, replays review. A
    // single shared Hero would carry nothing.
    const produce = await workerApi<{ digest: string }>(request, origin, "patch", `/v1/graphs/${graphID}`, {
      expectedDigest: graph.digest,
      task: { id: "produce", value: { hero: "local/e2e-hero-a", goal: "Produce the marker.", budget: { tokens: 4000 } } },
      localHero: localHero("e2e-hero-a", keyA, stamp),
    });
    const transform = await workerApi<{ digest: string }>(request, origin, "patch", `/v1/graphs/${graphID}`, {
      expectedDigest: produce.digest,
      task: {
        id: "transform",
        value: { hero: "local/e2e-hero-b", goal: "Transform the marker.", budget: { tokens: 4000 }, depends: ["produce"] },
      },
      localHero: localHero("e2e-hero-b", keyB, stamp),
    });
    await workerApi(request, origin, "patch", `/v1/graphs/${graphID}`, {
      expectedDigest: transform.digest,
      task: {
        id: "review",
        value: { hero: "local/e2e-hero-c", goal: "Review the marker.", budget: { tokens: 4000 }, depends: ["transform"] },
      },
      localHero: localHero("e2e-hero-c", keyC, stamp),
    });
    const v1 = await workerApi<{ version: number }>(request, origin, "post", `/v1/graphs/${graphID}/publish`);
    expect(v1.version).toBe(1);
    await workerApi(request, origin, "put", `/v1/projects/${projectID}/graph-bindings/${graphID}`, {
      enabled: true, revision: "v000001",
    });
    const started = await workerApi<{ runId: string }>(
      request, origin, "post", `/v1/graphs/${graphID}/runs`, { sessionId: session.id },
    );
    const readRun = (runId: string) => workerApi<RunDetail>(
      request, origin, "get", `/v1/sessions/${session.id}/graph-runs/${runId}`,
    );
    const waitTerminal = async (runId: string) => {
      let detail = await readRun(runId);
      const deadline = Date.now() + 60_000;
      while (!TERMINAL_FLOW_STATES.has(detail.run.state) && Date.now() < deadline) {
        await new Promise((resolve) => setTimeout(resolve, 500));
        detail = await readRun(runId);
      }
      expect(TERMINAL_FLOW_STATES.has(detail.run.state), `Run did not settle: ${describeRun(detail)}`).toBeTruthy();
      return detail;
    };
    const source = await waitTerminal(started.runId);
    expect(source.run.state, describeRun(source)).toBe("completed");
    expect(providerA.requests).toHaveLength(1);
    expect(providerB.requests).toHaveLength(1);
    expect(providerC.requests).toHaveLength(1);

    // v2 switches the transform Hero's model to provider D. The graph patch's
    // localHero is create-only; editing an existing draft is the hero endpoint's
    // whole-document CAS (PATCH /v1/graphs/{id}/heroes/{handle}).
    const heroB = await workerApi<{ digest: string }>(
      request, origin, "get", `/v1/graphs/${graphID}/heroes/e2e-hero-b`,
    );
    const switched = await workerApi<{ digest: string }>(
      request, origin, "patch", `/v1/graphs/${graphID}/heroes/e2e-hero-b`,
      { expectedDigest: heroB.digest, document: localHero("e2e-hero-b", keyD, stamp) },
    );
    const v2 = await workerApi<{ version: number }>(request, origin, "post", `/v1/graphs/${graphID}/publish`);
    expect(v2.version).toBe(2);
    expect(switched.digest).not.toBe(heroB.digest);

    const panel = await openForkPanel(page, projectID, session.id);
    await expect(panel.getByRole("button", { name: "Confirm fork" })).toHaveCount(0);
    await panel.getByLabel("Replay from task").selectOption("review");
    await panel.getByLabel("Target revision").selectOption("v000002");
    await panel.getByRole("button", { name: "Preview" }).click();

    const report = page.getByTestId("graph-fork-report");
    await expect(report).toBeVisible();
    await expect(report).toContainText("1 completed task(s) kept");
    await expect(report.locator(".graph-fork-handles")).toHaveText("produce");
    // The changed ancestor carries the identity reason; fromTask itself is always
    // "replayed from fromTask" (graphrun/fork.go).
    const transformRerun = report.locator("li").filter({ hasText: "transform" });
    await expect(transformRerun).toContainText("execution identity changed in the target revision");
    const reviewRerun = report.locator("li").filter({ hasText: "review" });
    await expect(reviewRerun).toContainText("replayed from fromTask");

    await report.getByRole("button", { name: "Confirm fork" }).click();

    const deadline = Date.now() + 30_000;
    let forkedRunId = "";
    while (!forkedRunId && Date.now() < deadline) {
      const runs = await workerApi<{ runId: string }[]>(
        request, origin, "get", `/v1/sessions/${session.id}/graph-runs`,
      );
      forkedRunId = runs.find((run) => run.runId !== started.runId)?.runId ?? "";
      if (!forkedRunId) await new Promise((resolve) => setTimeout(resolve, 300));
    }
    expect(forkedRunId, "fork run never appeared in the session's run list").not.toBe("");
    const fork = await waitTerminal(forkedRunId);
    expect(fork.run.state, describeRun(fork)).toBe("completed");
    expect(fork.run.flowVersionId).toBe(`${graphID}@v000002`);
    expect(fork.run.forkedFromTask).toBe("review");
    // produce carried (A untouched), transform re-ran under the new model (D, not
    // B), review replayed (C's second answer).
    expect(providerA.requests).toHaveLength(1);
    expect(providerB.requests).toHaveLength(1);
    expect(providerC.requests).toHaveLength(2);
    expect(providerD.requests).toHaveLength(1);

    const sourceAfter = await readRun(started.runId);
    expect(sourceAfter.run.state).toBe("completed");
    expect(sourceAfter.run.totalTokensUsed).toBe(source.run.totalTokensUsed);
  } finally {
    await providerA.close();
    await providerB.close();
    await providerC.close();
    await providerD.close();
    if (projectID !== null) await ignoreFailure(() => workerApi(request, origin, "delete", `/v1/projects/${projectID}`));
    for (const id of modelIDs) await ignoreFailure(() => workerApi(request, origin, "delete", `/v1/model-profiles/${id}`));
    for (const id of providerIDs) await ignoreFailure(() => workerApi(request, origin, "delete", `/v1/provider-profiles/${id}`));
    if (graphPath !== null) rmSync(dirname(graphPath), { recursive: true, force: true });
    if (workspace !== null) rmSync(workspace, { recursive: true, force: true });
  }
});
