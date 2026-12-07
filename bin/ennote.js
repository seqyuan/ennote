#!/usr/bin/env node
"use strict";

const { spawn } = require("node:child_process");
const crypto = require("node:crypto");
const fs = require("node:fs");
const http = require("node:http");
const https = require("node:https");
const net = require("node:net");
const os = require("node:os");
const path = require("node:path");
const { parseArgs } = require("node:util");

const DEFAULT_PORT = "45131";
// LAN by default: `ennote start` opens the gate to the local network with TLS and
// a password. Loopback is still one flag away: `ennote start -H 127.0.0.1`.
const DEFAULT_HOSTNAME = "0.0.0.0";
// Mirrors ennogate's setupPassword bounds so a password typed here is one the
// gate would have accepted itself.
const MIN_PASSWORD_BYTES = 8;
const MAX_PASSWORD_BYTES = 72;
const START_TIMEOUT_MS = 45_000;
const STOP_TIMEOUT_MS = 15_000;
const PACK_INSPECT_TIMEOUT_MS = 15_000;
const PACK_REQUEST_TIMEOUT_MS = 15_000;
// Binaries live in a public repository so a fresh install can download them
// without a GitHub token: asset downloads from a private repository are
// authenticated, which an unauthenticated `npx` run cannot satisfy.
const DEFAULT_RELEASES_BASE = "https://github.com/seqyuan/ennote-bin/releases/download";

// releasesBase honours ENNOTE_RELEASES_BASE so a mirror (or an air-gapped
// install serving the release assets locally) can be used instead of GitHub.
// The value is read at call time, not import time, so a wrapper script that
// sets it still affects this process. HTTPS is enforced by requireHTTPS.
function releasesBase() {
  const override = String(process.env.ENNOTE_RELEASES_BASE ?? "").trim();
  return override === "" ? DEFAULT_RELEASES_BASE : override.replace(/\/+$/, "");
}

const BINARY_NAMES = ["ennogate", "ennoworker"];

function platformSuffix(platform = os.platform(), arch = os.arch()) {
  // Linux only (AGENTS.md "Platform Scope"). Other platforms are not a missing
  // build: the planned device app connects to a Linux Worker through the
  // intermediate-server path rather than running a Worker locally.
  if (platform !== "linux") {
    throw new Error(
      `Unsupported platform: ${platform}. Ennote runs on Linux only (x64/arm64); ` +
        "macOS/Windows workers are not built. See the project roadmap for the remote app direction.",
    );
  }
  if (!new Set(["x64", "arm64"]).has(arch)) {
    throw new Error(`Unsupported architecture: ${arch}`);
  }
  return `${platform}-${arch}`;
}

function runtimeBinDir(home) {
  return path.join(home, "bin");
}

function runtimePaths(packageDir, home, version, platform = os.platform(), arch = os.arch()) {
  const suffix = platformSuffix(platform, arch);
  // Check local bin cache first, fallback to npm-installed worker/ directory
  const cachedGate = path.join(runtimeBinDir(home), `ennogate-${version}-${suffix}`);
  const cachedWorker = path.join(runtimeBinDir(home), `ennoworker-${version}-${suffix}`);
  const bundledGate = path.join(packageDir, "worker", `ennogate-${suffix}`);
  const bundledWorker = path.join(packageDir, "worker", `ennoworker-${suffix}`);
  return {
    gate: fs.existsSync(cachedGate) ? cachedGate : bundledGate,
    worker: fs.existsSync(cachedWorker) ? cachedWorker : bundledWorker,
    staticDir: path.join(packageDir, "out"),
  };
}

function statePaths(home) {
  return {
    state: path.join(home, "ennote-state.json"),
    log: path.join(home, "logs", "ennote.log"),
    auth: path.join(home, "config", "auth.json"),
  };
}

// workerStatePath is the owner-only handshake file ennoworker writes and
// ennogate supervises (see internal/runtimeinfo.WorkerState).
function workerStatePath(home) {
  return path.join(home, "runtime", "worker-state.json");
}

function usageError(message) {
  const error = new Error(message);
  error.exitCode = 2;
  return error;
}

function validateRuntime(paths) {
  for (const [name, file] of [["ennogate", paths.gate], ["ennoworker", paths.worker]]) {
    if (!fs.existsSync(file)) throw new Error(`Missing ${name} binary: ${file}`);
  }
  const index = path.join(paths.staticDir, "index.html");
  if (!fs.existsSync(index)) throw new Error(`Missing static frontend: ${index}`);
}

function ensureDirectory(directory) {
  fs.mkdirSync(directory, { recursive: true, mode: 0o700 });
}

function readJSON(file) {
  try {
    return JSON.parse(fs.readFileSync(file, "utf8"));
  } catch {
    return null;
  }
}

function writeJSONAtomic(file, value) {
  ensureDirectory(path.dirname(file));
  const temporary = `${file}.tmp-${process.pid}-${crypto.randomBytes(4).toString("hex")}`;
  fs.writeFileSync(temporary, JSON.stringify(value), { mode: 0o600 });
  fs.renameSync(temporary, file);
}

function removeFile(file) {
  try { fs.unlinkSync(file); } catch (error) {
    if (error?.code !== "ENOENT") throw error;
  }
}

// compareVersions orders dotted numeric versions. A pre-release suffix sorts
// before the release it belongs to, so 0.5.0-rc1 < 0.5.0.
function compareVersions(left, right) {
  const parse = (value) => {
    const [core, ...pre] = String(value).split("-");
    return { parts: core.split(".").map((part) => Number.parseInt(part, 10) || 0), pre: pre.join("-") };
  };
  const a = parse(left);
  const b = parse(right);
  const length = Math.max(a.parts.length, b.parts.length);
  for (let index = 0; index < length; index += 1) {
    const difference = (a.parts[index] ?? 0) - (b.parts[index] ?? 0);
    if (difference !== 0) return difference;
  }
  if (a.pre === b.pre) return 0;
  if (a.pre === "") return 1;
  if (b.pre === "") return -1;
  return a.pre < b.pre ? -1 : 1;
}

// cachedBinaryVersions lists the versions that already have BOTH binaries for
// this platform, newest first. A version with only one binary is an abandoned
// partial download and must not be offered as a fallback. Selection is explicit
// rather than readdir order, which is filesystem-defined.
function cachedBinaryVersions(home, suffix) {
  const binDir = runtimeBinDir(home);
  let entries;
  try {
    entries = fs.readdirSync(binDir);
  } catch (error) {
    if (error?.code === "ENOENT") return [];
    throw error;
  }
  const versions = new Set();
  for (const entry of entries) {
    for (const name of BINARY_NAMES) {
      const postfix = `-${suffix}`;
      if (!entry.startsWith(`${name}-`) || !entry.endsWith(postfix)) continue;
      const version = entry.slice(name.length + 1, entry.length - postfix.length);
      if (version !== "") versions.add(version);
    }
  }
  return [...versions]
    .filter((version) => BINARY_NAMES.every((name) => fs.existsSync(path.join(binDir, `${name}-${version}-${suffix}`))))
    .sort((a, b) => compareVersions(b, a));
}

function isPidAlive(pid) {
  if (!Number.isInteger(pid) || pid <= 0) return false;
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function healthCheck(url, timeoutMs = 2_000) {
  return new Promise((resolve) => {
    let settled = false;
    const finish = (value) => {
      if (settled) return;
      settled = true;
      resolve(value);
    };
    const target = String(url ?? "");
    // The gate speaks HTTPS whenever ENNOTE_TLS_CERT/ENNOTE_TLS_KEY are set, and
    // a LAN certificate is normally self-signed. Probing it over http made the
    // CLI declare a healthy TLS gate dead and kill it 45s after starting it.
    // This probe sends no credentials and only asks whether /api/health answers,
    // so it skips chain verification; browsers still enforce TLS on every real
    // request.
    const secure = target.startsWith("https://");
    const options = secure ? { rejectUnauthorized: false } : {};
    const request = (secure ? https : http).get(`${target}/api/health`, options, (response) => {
      let body = "";
      response.setEncoding("utf8");
      response.on("data", (chunk) => { body += chunk; });
      response.on("end", () => {
        if (response.statusCode !== 200) return finish(false);
        try {
          finish(JSON.parse(body).status === "ok");
        } catch {
          finish(false);
        }
      });
    });
    request.once("error", () => finish(false));
    request.setTimeout(timeoutMs, () => {
      request.destroy();
      finish(false);
    });
  });
}

function canBind(port, hostname) {
  return new Promise((resolve) => {
    const server = net.createServer();
    server.unref();
    server.once("error", () => resolve(false));
    server.listen(Number(port), hostname, () => server.close(() => resolve(true)));
  });
}

async function waitForExit(pid, timeoutMs) {
  const deadline = Date.now() + timeoutMs;
  while (isPidAlive(pid) && Date.now() < deadline) await sleep(100);
  return !isPidAlive(pid);
}

// tlsConfigured mirrors ennogate's rule (resolveGateAccess): the gate serves
// HTTPS when a certificate pair is present, or when ENNOTE_TLS_AUTOGEN=1 makes it
// generate one for a LAN bind. Read at call time so a wrapper that exports them
// still affects this process.
function tlsConfigured() {
  if (String(process.env.ENNOTE_TLS_AUTOGEN ?? "").trim() === "1") return true;
  return Boolean(
    String(process.env.ENNOTE_TLS_CERT ?? "").trim() &&
    String(process.env.ENNOTE_TLS_KEY ?? "").trim(),
  );
}

// validatePassword enforces the same bounds as the gate's /api/auth/setup.
// Byte length, not character count: bcrypt truncates at 72 bytes.
function validatePassword(password) {
  const bytes = Buffer.byteLength(String(password ?? ""), "utf8");
  if (bytes < MIN_PASSWORD_BYTES || bytes > MAX_PASSWORD_BYTES) {
    throw new Error(`Password must be between ${MIN_PASSWORD_BYTES} and ${MAX_PASSWORD_BYTES} bytes`);
  }
}

function serviceURL(hostname, port) {
  const displayHost = hostname === "0.0.0.0" ? "127.0.0.1" : hostname;
  const urlHost = displayHost.includes(":") && !displayHost.startsWith("[") ? `[${displayHost}]` : displayHost;
  return `${tlsConfigured() ? "https" : "http"}://${urlHost}:${port}`;
}

function createLogger(logFile, quiet) {
  ensureDirectory(path.dirname(logFile));
  return (message) => {
    const line = `[${new Date().toISOString()}] ${message}`;
    fs.appendFileSync(logFile, `${line}\n`, { mode: 0o600 });
    if (!quiet) console.error(line);
  };
}

function requireHTTPS(url) {
  if (!String(url).startsWith("https://")) {
    throw new Error(`refusing non-HTTPS download: ${url}`);
  }
}

function downloadFile(url, destPath) {
  return new Promise((resolve, reject) => {
    try { requireHTTPS(url); } catch (error) { return reject(error); }
    const file = fs.createWriteStream(destPath, { mode: 0o500 });
    const request = https.get(url, (response) => {
      if (response.statusCode === 302 || response.statusCode === 301 || response.statusCode === 307 || response.statusCode === 308) {
        file.close();
        fs.unlinkSync(destPath);
        return downloadFile(response.headers.location, destPath).then(resolve, reject);
      }
      if (response.statusCode !== 200) {
        file.close();
        fs.unlinkSync(destPath);
        return reject(new Error(`HTTP ${response.statusCode} for ${url}`));
      }
      response.pipe(file);
      file.once("finish", () => {
        file.close();
        fs.chmodSync(destPath, 0o700);
        resolve();
      });
    });
    request.once("error", (error) => {
      file.close();
      try { fs.unlinkSync(destPath); } catch {}
      reject(error);
    });
    request.setTimeout(120_000, () => {
      request.destroy();
      file.close();
      try { fs.unlinkSync(destPath); } catch {}
      reject(new Error(`Download timed out: ${url}`));
    });
  });
}

function parseSHA256SUMS(text, filename) {
  const needle = filename.replace(/\\/g, "/");
  for (const line of String(text).split(/\r?\n/)) {
    const match = line.match(/^([a-fA-F0-9]{64})\s+\*?(\S+)\s*$/);
    if (!match) continue;
    const listed = match[2].replace(/^\.\//, "").split("/").pop();
    if (listed === needle) return match[1].toLowerCase();
  }
  throw new Error(`SHA256SUMS has no entry for ${filename}`);
}

function fileSHA256(filePath) {
  return crypto.createHash("sha256").update(fs.readFileSync(filePath)).digest("hex");
}

function verifyFileSHA256(filePath, expected) {
  const actual = fileSHA256(filePath);
  if (actual !== expected.toLowerCase()) {
    throw new Error(`checksum mismatch for ${path.basename(filePath)}`);
  }
}

function downloadText(url) {
  return new Promise((resolve, reject) => {
    try { requireHTTPS(url); } catch (error) { return reject(error); }
    const request = https.get(url, (response) => {
      if (response.statusCode === 302 || response.statusCode === 301 || response.statusCode === 307 || response.statusCode === 308) {
        return downloadText(response.headers.location).then(resolve, reject);
      }
      if (response.statusCode !== 200) {
        return reject(new Error(`HTTP ${response.statusCode} for ${url}`));
      }
      const chunks = [];
      response.on("data", (chunk) => chunks.push(chunk));
      response.on("end", () => resolve(Buffer.concat(chunks).toString("utf8")));
    });
    request.once("error", reject);
    request.setTimeout(60_000, () => {
      request.destroy();
      reject(new Error(`Download timed out: ${url}`));
    });
  });
}

async function ensureBinaries(home, pkg, log, platform = os.platform(), arch = os.arch(), download = {}) {
  const suffix = platformSuffix(platform, arch);
  const version = pkg.version;
  const binDir = runtimeBinDir(home);
  ensureDirectory(binDir);
  const binaryPath = (name, at) => path.join(binDir, `${name}-${at}-${suffix}`);
  const missing = BINARY_NAMES.filter((name) => !fs.existsSync(binaryPath(name, version)));
  if (missing.length === 0) return { version, fallback: false };

  const base = releasesBase();
  const fetchText = download.downloadText ?? downloadText;
  const fetchFile = download.downloadFile ?? downloadFile;
  const sumsUrl = `${base}/v${version}/SHA256SUMS`;
  log(`Downloading ${missing.length} binary(s) for ${suffix}...`);
  try {
    const sumsText = await fetchText(sumsUrl);
    for (const name of missing) {
      const filename = `${name}-${suffix}`;
      const dest = binaryPath(name, version);
      const expected = parseSHA256SUMS(sumsText, filename);
      try {
        await fetchFile(`${base}/v${version}/${filename}`, dest);
        verifyFileSHA256(dest, expected);
      } catch (error) {
        // Never leave a partial or unverified binary behind: it would look like
        // a usable cache entry to the next run.
        removeFile(dest);
        throw error;
      }
    }
    return { version, fallback: false };
  } catch (error) {
    // Downloading needs GitHub. A local-first runtime should still start from a
    // binary that is already on disk rather than fail on a network the user may
    // not have, so an older cached version is better than no server.
    const fallback = cachedBinaryVersions(home, suffix)[0];
    if (!fallback) {
      throw new Error(
        `failed to install Ennote ${version} binaries: ${error.message}; ` +
        `attempted ${sumsUrl} and found no complete cached build under ${binDir} for ${suffix}. ` +
        `Install the release assets manually or set ENNOTE_RELEASES_BASE to a mirror.`,
      );
    }
    log(
      `warning: failed to install Ennote ${version} binaries (${error.message}); ` +
      `using cached ${fallback} for ${suffix} instead. ` +
      `The Worker is older than the CLI's expected ${version}; re-run with network access to update.`,
    );
    return { version: fallback, fallback: true };
  }
}

async function startService(options) {
  const { home, packageDir, port, hostname, json } = options;
  const lan = !isLoopbackHostname(hostname);
  if (lan) {
    // The default posture: every interface, TLS via a certificate the gate
    // generates under ~/.ennote/tls when the operator supplied none. An explicit
    // ENNOTE_TLS_CERT/ENNOTE_TLS_KEY pair still takes precedence inside the gate.
    process.env.ENNOTE_ALLOW_LAN = "1";
    process.env.ENNOTE_TLS_AUTOGEN = "1";
  }
  const files = statePaths(home);
  const url = serviceURL(hostname, port);
  const log = createLogger(files.log, json);
  const existing = readJSON(files.state);
  if (existing && isPidAlive(existing.pid)) {
    const healthy = await healthCheck(existing.url ?? url);
    if (healthy) return { alreadyRunning: true, pid: existing.pid, url: existing.url ?? url };
    throw new Error(`ennogate process ${existing.pid} is alive but unhealthy`);
  }
  if (existing) removeFile(files.state);
  // Same precondition ennogate enforces (resolveGateAccess). On a first run with
  // a terminal, collect the password here instead of failing: LAN is the default,
  // so "start" must not dead-end on a fresh install. Without a TTY (systemd,
  // containers) there is nobody to ask, so say what to do instead.
  if (lan && !fs.existsSync(files.auth)) {
    if (process.stdin.isTTY && process.stderr.isTTY) {
      console.error("First run: set the local password. LAN access is on by default, and this password is its only boundary.");
      await promptPassword(home);
    } else {
      throw new Error(
        "LAN access requires a local password first: run `ennote passwd` in a terminal, " +
        "or start on loopback (`ennote start -H 127.0.0.1`) and complete setup in the browser",
      );
    }
  }
  if (lan) {
    log(`LAN access is on: every device on this network can reach ${url}; the local password is the only access boundary`);
  }
  if (!await canBind(port, hostname)) throw new Error(`Port ${port} is already in use on ${hostname}`);

  const pkg = JSON.parse(fs.readFileSync(path.join(packageDir, "package.json"), "utf8"));
  const binaries = await ensureBinaries(home, pkg, log);
  const runtime = runtimePaths(packageDir, home, binaries.version);
  validateRuntime(runtime);
  ensureDirectory(home);
  const output = fs.openSync(files.log, "a", 0o600);
  const child = spawn(runtime.gate, [], {
    detached: true,
    env: {
      ...process.env,
      ENNOTE_HOME: home,
      ENNOTE_STATIC_DIR: runtime.staticDir,
      ENNOTE_WORKER_PATH: runtime.worker,
      ...(fs.existsSync(path.join(packageDir, "skills"))
        ? { ENNOTE_BUILTIN_SKILLS_DIR: path.join(packageDir, "skills") }
        : {}),
      PORT: String(port),
      ENNOTE_HOSTNAME: hostname,
    },
    stdio: ["ignore", output, output],
  });
  child.unref();
  fs.closeSync(output);
  writeJSONAtomic(files.state, {
    version: 1,
    pid: child.pid,
    port: String(port),
    hostname,
    url,
    // Which build is actually serving: an offline start can run a cached
    // version older than this CLI, and that has to be recoverable after the
    // fact rather than only visible in one warning line.
    binaryVersion: binaries.version,
    binaryFallback: binaries.fallback,
    startedAt: new Date().toISOString(),
  });
  log(`starting ennogate pid=${child.pid} url=${url} bin=${binaries.version}${binaries.fallback ? " (cached fallback)" : ""}`);

  const deadline = Date.now() + START_TIMEOUT_MS;
  while (Date.now() < deadline) {
    if (!isPidAlive(child.pid)) {
      removeFile(files.state);
      throw new Error("ennogate exited before becoming ready; inspect ennote logs");
    }
    if (await healthCheck(url)) return { alreadyRunning: false, pid: child.pid, url };
    await sleep(150);
  }
  try { process.kill(child.pid, "SIGTERM"); } catch {}
  if (!await waitForExit(child.pid, 3_000)) {
    try { process.kill(child.pid, "SIGKILL"); } catch {}
  }
  removeFile(files.state);
  throw new Error(`ennogate did not become ready within ${START_TIMEOUT_MS / 1000}s`);
}

async function stopService(home) {
  const files = statePaths(home);
  const state = readJSON(files.state);
  if (!state) return { stopped: false };
  if (!isPidAlive(state.pid)) {
    removeFile(files.state);
    return { stopped: false, stale: true };
  }
  try { process.kill(state.pid, "SIGTERM"); } catch {}
  if (!await waitForExit(state.pid, STOP_TIMEOUT_MS)) {
    try { process.kill(state.pid, "SIGKILL"); } catch {}
    await waitForExit(state.pid, 2_000);
  }
  removeFile(files.state);
  return { stopped: true };
}

async function serviceStatus(home) {
  const state = readJSON(statePaths(home).state);
  if (!state || !isPidAlive(state.pid)) {
    return { running: false, stale: Boolean(state) };
  }
  const healthy = await healthCheck(state.url);
  return {
    running: healthy,
    healthy,
    pid: state.pid,
    url: state.url,
    port: state.port,
    ...(state.binaryVersion ? { binaryVersion: state.binaryVersion, binaryFallback: Boolean(state.binaryFallback) } : {}),
  };
}

function isLoopbackHostname(hostname) {
  const name = String(hostname ?? "").replace(/^\[|\]$/g, "").toLowerCase();
  if (name === "localhost" || name === "::1") return true;
  const match = name.match(/^127\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/);
  return Boolean(match) && match.slice(1).every(part => Number(part) <= 255);
}

// loadWorkerEndpoint reads the Worker handshake written by ennoworker and
// refuses anything that is not a live loopback http Worker: ennote pack inspect
// talks to the real Worker instead of re-implementing pack parsing in Node.
function loadWorkerEndpoint(home) {
  const file = workerStatePath(home);
  if (!fs.existsSync(file)) {
    throw new Error(`Ennote Worker is not running (${file} is missing). Start it with: ennote start`);
  }
  let state;
  try {
    state = JSON.parse(fs.readFileSync(file, "utf8"));
  } catch {
    throw new Error(`Ennote Worker state ${file} is unreadable. Restart it with: ennote restart`);
  }
  let parsed;
  try {
    parsed = new URL(String(state?.url ?? ""));
  } catch {
    throw new Error(`Ennote Worker state ${file} has an invalid url: ${state?.url ?? ""}`);
  }
  if (parsed.protocol !== "http:") {
    throw new Error(`refusing Worker url ${state.url}: expected http:`);
  }
  if (!isLoopbackHostname(parsed.hostname)) {
    throw new Error(`refusing non-loopback Worker url ${state.url}`);
  }
  if (!isPidAlive(state.pid)) {
    throw new Error(`Ennote Worker pid ${state.pid} is not running. Start it with: ennote start`);
  }
  if (typeof state.bootstrapToken !== "string" || state.bootstrapToken === "") {
    throw new Error(`Ennote Worker state ${file} has no bootstrap token. Restart it with: ennote restart`);
  }
  return { url: parsed.origin, token: state.bootstrapToken, pid: state.pid, instanceId: state.instanceId };
}

function postJSON(url, body, headers, timeoutMs) {
  return httpRequest("POST", url, body, headers, timeoutMs);
}

// httpRequest is the one place the CLI talks to the Worker. GET/DELETE carry no
// body; POST serializes it. The Worker url is already pinned to loopback http by
// loadWorkerEndpoint, so no transport negotiation happens here.
function httpRequest(method, url, body, headers, timeoutMs) {
  return new Promise((resolve, reject) => {
    const payload = body === undefined || body === null ? null : Buffer.from(JSON.stringify(body), "utf8");
    const request = http.request(url, {
      method,
      headers: payload
        ? { "Content-Type": "application/json", "Content-Length": payload.length, ...headers }
        : headers,
    }, (response) => {
      const chunks = [];
      response.on("data", (chunk) => chunks.push(chunk));
      response.on("end", () => resolve({
        statusCode: response.statusCode ?? 0,
        body: Buffer.concat(chunks).toString("utf8"),
      }));
    });
    request.once("error", reject);
    request.setTimeout(timeoutMs, () => {
      request.destroy(new Error(`Worker request timed out after ${timeoutMs / 1000}s`));
    });
    request.end(payload ?? undefined);
  });
}

// decodeWorkerResponse unwraps the Worker error envelope and the data envelope.
// A 204 (pack remove) has no data and yields null.
function decodeWorkerResponse(response, action) {
  if (response.statusCode < 200 || response.statusCode >= 300) {
    let message = `Worker returned HTTP ${response.statusCode}`;
    let code;
    try {
      const parsed = JSON.parse(response.body);
      code = parsed?.error?.code;
      if (parsed?.error?.message) message = parsed.error.message;
    } catch {
      // A non-JSON error body keeps the status-only message.
    }
    const error = new Error(code ? `${message} (${code})` : message);
    error.code = code;
    error.statusCode = response.statusCode;
    throw error;
  }
  if (response.statusCode === 204 || response.body.trim() === "") return null;
  let parsed;
  try {
    parsed = JSON.parse(response.body);
  } catch {
    throw new Error(`Worker returned an unreadable ${action} response`);
  }
  if (!parsed || typeof parsed !== "object" || parsed.data == null) {
    throw new Error(`Worker returned an unexpected ${action} response`);
  }
  return parsed.data;
}

// requestJSON performs one authenticated Worker call. Every pack command except
// install is GET/DELETE; install reuses postJSON so its body and headers stay in
// one place.
async function requestJSON(endpoint, method, pathname, options = {}) {
  if (method === "POST") {
    const response = await postJSON(
      `${endpoint.url}${pathname}`,
      options.body,
      { Authorization: `Bearer ${endpoint.token}` },
      options.timeoutMs ?? PACK_REQUEST_TIMEOUT_MS,
    );
    return decodeWorkerResponse(response, options.action ?? "pack");
  }
  const response = await httpRequest(
    method,
    `${endpoint.url}${pathname}`,
    undefined,
    { Authorization: `Bearer ${endpoint.token}` },
    options.timeoutMs ?? PACK_REQUEST_TIMEOUT_MS,
  );
  return decodeWorkerResponse(response, options.action ?? "pack");
}

async function requestPackInspect(endpoint, target, options = {}) {
  const body = {
    source: { kind: "path", path: target },
    includeDocuments: Boolean(options.documents),
  };
  if (options.expectedDigest) body.expectedDigest = options.expectedDigest;
  const response = await postJSON(
    `${endpoint.url}/v1/packs/inspect`,
    body,
    { Authorization: `Bearer ${endpoint.token}` },
    options.timeoutMs ?? PACK_INSPECT_TIMEOUT_MS,
  );
  return decodeWorkerResponse(response, "inspect");
}

function formatPackSummary(data) {
  const pack = data.pack ?? {};
  const container = data.container ?? {};
  const signature = data.signature ?? {};
  const lines = [];
  lines.push(`${pack.name ?? "(unnamed pack)"} (${pack.id ?? "?"}@${pack.version ?? "?"})`);
  if (pack.description) lines.push(pack.description);
  lines.push(`Source:   ${data.source?.path ?? "?"} (${container.kind ?? "?"}, ${container.bytes ?? 0} bytes)`);
  lines.push(signature.present
    ? `Signature: ${signature.algorithm} at ${signature.path} — UNVERIFIED (inspect never verifies signatures)`
    : "Signature: Unsigned");
  lines.push(`Manifest: ${data.manifestDigest ?? "?"}`);
  lines.push(`Pack:     ${data.packDigest ?? "?"}`);

  const flows = data.flows ?? [];
  lines.push(`Flows (${flows.length})`);
  for (const flow of flows) {
    lines.push(`  - ${flow.id} [${flow.format}] ${flow.taskCount} task(s), ${flow.checkTasks} check, ${flow.fanOutTasks} fan-out, ${flow.maxTotalTokens} tokens`);
  }
  const heroes = data.heroes ?? [];
  lines.push(`Heroes (${heroes.length})`);
  for (const hero of heroes) {
    lines.push(`  - ${hero.handle} (${hero.scope}) ${hero.authority}, tools: ${(hero.allowedTools ?? []).join(", ") || "none"}`);
  }
  const skills = data.skills ?? [];
  lines.push(`Skills (${skills.length})`);
  for (const skill of skills) {
    lines.push(`  - ${skill.kind === "external" ? skill.ref : skill.id} (${skill.kind})`);
  }
  // External MCP profile refs are reported but never resolved: the summary says
  // so explicitly so a reviewer does not read the line as an installed profile.
  const mcp = data.mcp ?? [];
  if (mcp.length > 0) {
    lines.push(`MCP (${mcp.length})`);
    for (const profile of mcp) {
      lines.push(`  - ${profile.ref} (external ref, not resolved or executed)`);
    }
  }
  const envelope = data.capabilityEnvelope ?? {};
  lines.push(`Checks:   ${(envelope.checkCommands ?? []).join(", ") || "none"}`);
  lines.push(`Writes:   ${(envelope.writes ?? []).join(", ") || "none"}`);
  lines.push(`Files:    ${data.filesTotal ?? 0}${data.filesTruncated ? " (truncated)" : ""}`);

  const warnings = data.warnings ?? [];
  lines.push(`Warnings (${warnings.length})`);
  for (const warning of warnings) lines.push(`  - ${warning.code} (${warning.severity}): ${warning.message}`);
  return lines.join("\n");
}

async function packCommand(home, positionals, values) {
  const action = positionals[1];
  const target = positionals[2];
  if (action === "inspect") {
    if (!target) {
      throw usageError("Usage: ennote pack inspect <file|dir> [--json] [--documents]");
    }
    const endpoint = loadWorkerEndpoint(home);
    const data = await requestPackInspect(endpoint, path.resolve(target), {
      documents: values.documents,
    });
    if (values.json) console.log(JSON.stringify(data));
    else console.log(formatPackSummary(data));
    return;
  }
  if (action === "install") {
    if (!target) {
      throw usageError("Usage: ennote pack install <file|dir> [--dry-run] [--json] [--as-flow old=new] [--as-hero old=new]");
    }
    // Renames are validated before the Worker is contacted, so a typo is a
    // usage error instead of a refused install.
    const renames = {
      flows: parsePackRenames(values["as-flow"], "--as-flow"),
      heroes: parsePackRenames(values["as-hero"], "--as-hero"),
    };
    const endpoint = loadWorkerEndpoint(home);
    const plan = await requestPackInstall(endpoint, path.resolve(target), {
      dryRun: Boolean(values["dry-run"]),
      renames,
    });
    if (values.json) console.log(JSON.stringify(plan));
    else console.log(formatPackInstallPlan(plan, { dryRun: Boolean(values["dry-run"]) }));
    return;
  }
  if (action === "list") {
    const endpoint = loadWorkerEndpoint(home);
    const summaries = await requestJSON(endpoint, "GET", "/v1/packs", { action: "pack list" });
    if (values.json) console.log(JSON.stringify(summaries ?? []));
    else console.log(formatPackList(summaries ?? []));
    return;
  }
  if (action === "remove") {
    if (!target) {
      throw usageError("Usage: ennote pack remove <publisher>/<name> [--force] [--json]");
    }
    const packId = parsePackID(target);
    const endpoint = loadWorkerEndpoint(home);
    const [publisher, name] = packId.split("/");
    const query = values.force ? "?force=1" : "";
    const pathname = `/v1/packs/${encodeURIComponent(publisher)}/${encodeURIComponent(name)}${query}`;
    // A 204 carries no body; the CLI still reports the same shape as --json so
    // scripts do not have to special-case the empty response.
    const data = (await requestJSON(endpoint, "DELETE", pathname, { action: "pack remove" })) ?? {
      packId,
      removed: true,
    };
    if (values.json) console.log(JSON.stringify(data));
    else console.log(`Removed ${data.packId ?? packId}${values.force ? " (forced)" : ""}`);
    return;
  }
  throw usageError(
    `Unknown pack command: ${action ?? ""}\nUsage: ennote pack <inspect|install|list|remove> ...`,
  );
}

// parsePackRenames turns repeated --as-flow/--as-hero old=new flags into the
// renames object. A rename only changes the installed store id.
function parsePackRenames(entries, flag) {
  const renames = {};
  for (const entry of entries ?? []) {
    const text = String(entry);
    const separator = text.indexOf("=");
    if (separator <= 0 || separator === text.length - 1) {
      throw usageError(`${flag} expects old=new, got ${text}`);
    }
    const from = text.slice(0, separator).trim();
    const to = text.slice(separator + 1).trim();
    if (from === "" || to === "") throw usageError(`${flag} expects old=new, got ${text}`);
    if (Object.prototype.hasOwnProperty.call(renames, from) && renames[from] !== to) {
      throw usageError(`${flag} maps ${from} twice (${renames[from]} and ${to})`);
    }
    renames[from] = to;
  }
  return renames;
}

// parsePackID validates <publisher>/<name> before it goes on the wire: a bad id
// is a usage error, not a Worker 400/404.
function parsePackID(value) {
  const segments = String(value).split("/");
  if (segments.length !== 2 || segments.some(segment => segment === "" || segment === "." || segment === "..")) {
    throw usageError(`pack id must be <publisher>/<name>, got ${value}`);
  }
  return segments.join("/");
}

async function requestPackInstall(endpoint, target, options = {}) {
  const body = { source: { kind: "path", path: target }, dryRun: Boolean(options.dryRun) };
  const renames = options.renames ?? {};
  const encoded = {};
  if (Object.keys(renames.flows ?? {}).length > 0) encoded.flows = renames.flows;
  if (Object.keys(renames.heroes ?? {}).length > 0) encoded.heroes = renames.heroes;
  if (Object.keys(encoded).length > 0) body.renames = encoded;
  return requestJSON(endpoint, "POST", "/v1/packs/install", { body, action: "pack install" });
}

function formatPackActionCounts(actions) {
  const counts = new Map();
  for (const action of actions) {
    counts.set(action.action, (counts.get(action.action) ?? 0) + 1);
  }
  return [...counts.entries()]
    .sort(([left], [right]) => left.localeCompare(right))
    .map(([name, count]) => `${count} ${name}`)
    .join(", ");
}

function formatPackInstallPlan(plan, options = {}) {
  const pack = plan?.pack ?? {};
  const lines = [];
  const headline = plan?.reinstall === "noop"
    ? "Already installed"
    : options.dryRun ? "Dry run (nothing written)" : "Installed";
  lines.push(`${headline}: ${pack.name ?? "(unnamed pack)"} (${pack.id ?? "?"}@${pack.version ?? "?"})`);
  lines.push(`Manifest: ${plan?.manifestDigest ?? "?"}`);
  lines.push(`Pack:     ${plan?.packDigest ?? "?"}`);

  const actions = plan?.actions ?? [];
  lines.push(`Actions (${actions.length}): ${formatPackActionCounts(actions) || "none"}`);
  for (const action of actions) {
    const scope = action.scope ? ` (${action.scope})` : "";
    lines.push(`  - ${action.action} ${action.kind} ${action.storeId}${scope}`);
  }

  const state = plan?.state;
  if (state) {
    lines.push(`State:    ${state.installState ?? "?"}; flows ${state.flows?.length ?? 0}, heroes ${state.heroes?.length ?? 0}, skills ${state.skills?.length ?? 0}`);
    const drafts = (state.flows ?? []).filter(flow => !flow.publishedRevision);
    if (drafts.length > 0) {
      lines.push(`Disabled: ${drafts.map(flow => flow.storeId).join(", ")} (draft Graph, no published revision — publish it to enable runs)`);
    }
    if (state.source?.path) lines.push(`Source:   ${state.source.path}`);
    const external = state.externalRefs ?? {};
    const externalSkills = external.skills ?? [];
    const externalMcp = external.mcp ?? [];
    if (externalSkills.length > 0 || externalMcp.length > 0) {
      lines.push(`Recorded (not installed): skills ${externalSkills.join(", ") || "none"}; mcp ${externalMcp.join(", ") || "none"}`);
    }
  } else if (options.dryRun) {
    lines.push("State:    not written (dry run)");
  }

  const blockers = plan?.blockers ?? [];
  lines.push(`Blockers (${blockers.length})`);
  for (const blocker of blockers) {
    lines.push(`  - ${blocker.code} (${blocker.severity ?? "error"}): ${blocker.message}`);
  }
  const warnings = plan?.warnings ?? [];
  lines.push(`Warnings (${warnings.length})`);
  for (const warning of warnings) {
    lines.push(`  - ${warning.code} (${warning.severity ?? "warning"}): ${warning.message}`);
  }
  return lines.join("\n");
}

function formatPackList(summaries) {
  if (summaries.length === 0) return "No Agent Packs installed.";
  const lines = [`Installed Agent Packs (${summaries.length})`];
  for (const summary of summaries) {
    const pack = summary.pack ?? {};
    lines.push(`  - ${pack.name ?? "(unnamed pack)"} (${pack.id ?? "?"}@${pack.version ?? "?"}) ${summary.installState ?? "?"}`);
    lines.push(`    flows ${summary.flowCount ?? 0}, heroes ${summary.heroCount ?? 0}, skills ${summary.skillCount ?? 0}; installed ${summary.installedAt ?? "?"}`);
  }
  return lines.join("\n");
}

// askPassword reads a secret without echoing it. readline.question echoes every
// keystroke, which put the password on screen and into terminal scrollback; raw
// mode with no echo keeps it off both. Streams are injectable so the no-echo
// contract is testable without a TTY.
function askPassword(question, { input = process.stdin, output = process.stderr } = {}) {
  return new Promise((resolve, reject) => {
    const wasRaw = Boolean(input.isRaw);
    let value = "";
    const finish = (error) => {
      input.removeListener("data", onData);
      try { input.setRawMode(wasRaw); } catch {}
      input.pause();
      output.write("\n");
      if (error) reject(error);
      else resolve(value);
    };
    const onData = (chunk) => {
      for (const ch of String(chunk)) {
        if (ch === "\r" || ch === "\n" || ch === "\u0004") return finish();
        if (ch === "\u0003") return finish(new Error("Password input cancelled"));
        if (ch === "\u007f" || ch === "\b") { value = value.slice(0, -1); continue; }
        if (ch === "\u0015") { value = ""; continue; }
        // Anything else control-shaped is ignored, never echoed.
        if (ch >= " ") value += ch;
      }
    };
    input.setEncoding("utf8");
    // Raw mode before the prompt: a fast typist (or a paste) must not land in the
    // window where the terminal still echoes.
    input.setRawMode(true);
    input.resume();
    output.write(question);
    input.on("data", onData);
  });
}

// promptPassword collects and stores a new local password. Shared by
// `ennote passwd` and the first-run path in startService so both enforce the
// gate's bounds and write the same 0600 bcrypt file.
async function promptPassword(home) {
  const authFile = statePaths(home).auth;
  ensureDirectory(path.dirname(authFile));
  const password = await askPassword("Enter password: ");
  validatePassword(password);
  const confirmation = await askPassword("Confirm password: ");
  if (password !== confirmation) throw new Error("Passwords do not match");
  const bcrypt = require("bcryptjs");
  writeJSONAtomic(authFile, { hash: bcrypt.hashSync(password, 10) });
}

async function setPassword(home, reset) {
  const authFile = statePaths(home).auth;
  ensureDirectory(path.dirname(authFile));
  if (reset) {
    removeFile(authFile);
    return { reset: true };
  }
  if (!process.stdin.isTTY) throw new Error("Password input requires an interactive terminal");
  await promptPassword(home);
  return { reset: false };
}

function printHelp(version) {
  console.log(`ennote v${version}
Usage: ennote [command] [options]

Commands:
  start           Start the ennogate service
  stop            Stop ennogate and its managed ennoworker
  restart         Restart the service
  status          Show service health
  logs            Show recent service logs
  passwd          Set the local password
  passwd --reset  Remove the local password and require setup
  pack inspect    Inspect an Agent Pack (.enpack or directory) without installing
  pack install    Install an Agent Pack from a .enpack file or directory
  pack list       List installed Agent Packs
  pack remove     Uninstall an Agent Pack (<publisher>/<name>)

Options:
  --port, -p      Browser-facing port (default ${DEFAULT_PORT})
  --hostname, -H  Bind address (default ${DEFAULT_HOSTNAME}, i.e. LAN with TLS)
                  Use -H 127.0.0.1 for loopback-only access
  --lan           Deprecated no-op: LAN is the default since 0.36.0
  --json          Machine-readable output (prints the Worker data payload)
  --documents     pack inspect: include flow, hero, and skill source text
  --dry-run       pack install: plan only and write nothing
  --as-flow       pack install: old=new rename of an installed Graph id
  --as-hero       pack install: old=new rename of an installed Hero handle
  --force         pack remove: override local edits and shared global Heroes
  --version, -v   Show version
  --help, -h      Show this help`);
}

async function main(argv = process.argv.slice(2)) {
  const packageDir = path.join(__dirname, "..");
  const pkg = JSON.parse(fs.readFileSync(path.join(packageDir, "package.json"), "utf8"));
  const { values, positionals } = parseArgs({
    args: argv,
    options: {
      port: { type: "string", short: "p", default: DEFAULT_PORT },
      hostname: { type: "string", short: "H", default: DEFAULT_HOSTNAME },
      lan: { type: "boolean", default: false },
      json: { type: "boolean", default: false },
      documents: { type: "boolean", default: false },
      "dry-run": { type: "boolean", default: false },
      "as-flow": { type: "string", multiple: true },
      "as-hero": { type: "string", multiple: true },
      force: { type: "boolean", default: false },
      reset: { type: "boolean", default: false },
      version: { type: "boolean", short: "v", default: false },
      help: { type: "boolean", short: "h", default: false },
    },
    strict: true,
    allowPositionals: true,
  });
  if (values.help) return printHelp(pkg.version);
  if (values.version) return console.log(pkg.version);
  const home = process.env.ENNOTE_HOME ?? path.join(os.homedir(), ".ennote");
  const command = positionals[0] ?? "start";
  let result;
  switch (command) {
    case "start":
      result = await startService({ home, packageDir, port: values.port, hostname: values.hostname, json: values.json });
      break;
    case "stop":
      result = await stopService(home);
      break;
    case "restart":
      await stopService(home);
      result = await startService({ home, packageDir, port: values.port, hostname: values.hostname, json: values.json });
      break;
    case "status":
      result = await serviceStatus(home);
      if (!result.running) process.exitCode = 1;
      break;
    case "logs": {
      const logFile = statePaths(home).log;
      const lines = fs.existsSync(logFile) ? fs.readFileSync(logFile, "utf8").split("\n").filter(Boolean).slice(-100) : [];
      console.log(lines.join("\n"));
      return;
    }
    case "passwd":
      result = await setPassword(home, values.reset);
      break;
    case "pack":
      // Every pack command talks to the running Worker instead of re-implementing
      // manifest parsing, installation, or store writes in Node.
      await packCommand(home, positionals, values);
      return;
    default:
      throw new Error(`Unknown command: ${command}`);
  }
  if (values.json) console.log(JSON.stringify(result));
  else if (command === "start" || command === "restart") console.log(result.url);
  else if (command === "status") console.log(result.running ? `ennote is running at ${result.url}` : "ennote is not running");
  else if (command === "stop") console.log(result.stopped ? "ennote stopped" : "ennote was not running");
  else if (command === "passwd") console.log(result.reset ? "password removed" : "password updated");
}

module.exports = {
  platformSuffix,
  runtimeBinDir,
  runtimePaths,
  statePaths,
  workerStatePath,
  serviceURL,
  defaultHostname: DEFAULT_HOSTNAME,
  validatePassword,
  askPassword,
  tlsConfigured,
  validateRuntime,
  healthCheck,
  isPidAlive,
  parseSHA256SUMS,
  fileSHA256,
  verifyFileSHA256,
  compareVersions,
  cachedBinaryVersions,
  releasesBase,
  ensureBinaries,
  startService,
  stopService,
  serviceStatus,
  setPassword,
  isLoopbackHostname,
  loadWorkerEndpoint,
  requestPackInspect,
  formatPackSummary,
  requestJSON,
  requestPackInstall,
  parsePackRenames,
  parsePackID,
  formatPackInstallPlan,
  formatPackList,
  packCommand,
  main,
};

if (require.main === module) {
  main().catch((error) => {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = Number.isInteger(error?.exitCode) ? error.exitCode : 1;
  });
}
