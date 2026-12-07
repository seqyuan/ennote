import { execFileSync } from "node:child_process";
import { EventEmitter } from "node:events";
import http from "node:http";
import https from "node:https";
import { createRequire } from "node:module";
import { resolve } from "node:path";
import { describe, expect, it, vi } from "vitest";

const root = resolve(import.meta.dirname, "../..");
const require = createRequire(import.meta.url);
const launcher = require(resolve(root, "bin/ennote.js")) as {
  platformSuffix(platform: string, arch: string): string;
  runtimeBinDir(home: string): string;
  runtimePaths(packageDir: string, home: string, version: string, platform: string, arch: string): {
    gate: string;
    worker: string;
    staticDir: string;
  };
  statePaths(home: string): { state: string; log: string; auth: string };
  serviceURL(hostname: string, port: string): string;
  defaultHostname: string;
  validatePassword(password: string): void;
  askPassword(question: string, streams?: {
    input: NodeJS.ReadStream & { isRaw?: boolean; setRawMode(mode: boolean): void };
    output: { write(chunk: string): boolean };
  }): Promise<string>;
  tlsConfigured(): boolean;
  healthCheck(url: string, timeoutMs?: number): Promise<boolean>;
  validateRuntime(paths: { gate: string; worker: string; staticDir: string }): void;
  parseSHA256SUMS(text: string, filename: string): string;
  fileSHA256(filePath: string): string;
  verifyFileSHA256(filePath: string, expected: string): void;
};

describe("ennote launcher", () => {
  it("selects matching ennogate and ennoworker binaries", () => {
    expect(launcher.platformSuffix("linux", "x64")).toBe("linux-x64");
    expect(launcher.platformSuffix("linux", "arm64")).toBe("linux-arm64");
    expect(() => launcher.platformSuffix("darwin", "arm64")).toThrow("Linux only");
    expect(() => launcher.platformSuffix("win32", "x64")).toThrow("Unsupported platform");

    const paths = launcher.runtimePaths("/package", "/home", "1.0.0", "linux", "arm64");
    // Falls back to bundled worker/ when cache is empty
    expect(paths.gate).toBe("/package/worker/ennogate-linux-arm64");
    expect(paths.worker).toBe("/package/worker/ennoworker-linux-arm64");
    expect(paths.staticDir).toBe("/package/out");
  });

  it("formats IPv4, wildcard and IPv6 service URLs", () => {
    expect(launcher.serviceURL("127.0.0.1", "45131")).toBe("http://127.0.0.1:45131");
    expect(launcher.serviceURL("0.0.0.0", "45131")).toBe("http://127.0.0.1:45131");
    expect(launcher.serviceURL("::1", "45131")).toBe("http://[::1]:45131");
  });

  it("defaults to a LAN bind and keeps loopback one flag away", () => {
    expect(launcher.defaultHostname).toBe("0.0.0.0");
    const help = execFileSync(process.execPath, [resolve(root, "bin/ennote.js"), "--help"], { encoding: "utf8" });
    expect(help).toContain("-H 127.0.0.1");
    expect(help).toContain("Deprecated no-op");
  });

  it("never echoes the password while reading it", async () => {
    const input = Object.assign(new EventEmitter(), {
      isRaw: false,
      setRawMode(this: { isRaw: boolean }, mode: boolean) { this.isRaw = mode; },
      resume() {}, pause() {}, setEncoding() {},
    });
    const output = { writes: [] as string[], write(chunk: string) { this.writes.push(chunk); return true; } };
    const pending = launcher.askPassword("Enter password: ", {
      input: input as unknown as NodeJS.ReadStream & { isRaw?: boolean; setRawMode(mode: boolean): void },
      output,
    });
    input.emit("data", "sup3r-secret");
    input.emit("data", "\r");
    await expect(pending).resolves.toBe("sup3r-secret");
    // The only bytes written are the prompt and a newline: no echo, no mask chars.
    expect(output.writes.join("")).toBe("Enter password: \n");
    expect(input.isRaw).toBe(false);
  });

  it("handles backspace, line clear and Ctrl-C without echoing", async () => {
    const makeInput = () => Object.assign(new EventEmitter(), {
      isRaw: false,
      setRawMode(this: { isRaw: boolean }, mode: boolean) { this.isRaw = mode; },
      resume() {}, pause() {}, setEncoding() {},
    });
    const output = { writes: [] as string[], write(chunk: string) { this.writes.push(chunk); return true; } };
    const streams = (input: EventEmitter) => ({
      input: input as unknown as NodeJS.ReadStream & { isRaw?: boolean; setRawMode(mode: boolean): void },
      output,
    });

    const editing = makeInput();
    const edited = launcher.askPassword("Enter password: ", streams(editing));
    editing.emit("data", "abc\u007f\u007fd"); // two backspaces -> "ad"
    editing.emit("data", "\u0015ef\r");       // Ctrl-U clears, then "ef"
    await expect(edited).resolves.toBe("ef");

    const cancelled = makeInput();
    const aborted = launcher.askPassword("Enter password: ", streams(cancelled));
    cancelled.emit("data", "partial\u0003");
    await expect(aborted).rejects.toThrow("cancelled");
    expect(output.writes.join("")).not.toContain("partial");
    expect(output.writes.join("")).not.toContain("abc");
  });

  it("enforces the gate's password bounds at the terminal too", () => {
    expect(() => launcher.validatePassword("short")).toThrow("between 8 and 72 bytes");
    expect(() => launcher.validatePassword("x".repeat(73))).toThrow("between 8 and 72 bytes");
    expect(() => launcher.validatePassword("correct-horse")).not.toThrow();
    // Bytes, not characters: a multi-byte password hits bcrypt's limit sooner.
    expect(() => launcher.validatePassword("密".repeat(25))).toThrow("between 8 and 72 bytes");
    expect(() => launcher.validatePassword("密".repeat(24))).not.toThrow();
  });

  it("treats certificate autogeneration as TLS for the advertised URL", () => {
    const previous = { cert: process.env.ENNOTE_TLS_CERT, key: process.env.ENNOTE_TLS_KEY, auto: process.env.ENNOTE_TLS_AUTOGEN };
    try {
      delete process.env.ENNOTE_TLS_CERT;
      delete process.env.ENNOTE_TLS_KEY;
      process.env.ENNOTE_TLS_AUTOGEN = "1";
      expect(launcher.tlsConfigured()).toBe(true);
      expect(launcher.serviceURL("0.0.0.0", "45131")).toBe("https://127.0.0.1:45131");
      process.env.ENNOTE_TLS_AUTOGEN = "0";
      expect(launcher.tlsConfigured()).toBe(false);
      expect(launcher.serviceURL("0.0.0.0", "45131")).toBe("http://127.0.0.1:45131");
    } finally {
      for (const [name, value] of Object.entries({ ENNOTE_TLS_CERT: previous.cert, ENNOTE_TLS_KEY: previous.key, ENNOTE_TLS_AUTOGEN: previous.auto })) {
        if (value === undefined) delete process.env[name];
        else process.env[name] = value;
      }
    }
  });

  it("advertises https exactly when the gate has a certificate pair", () => {
    const previous = { cert: process.env.ENNOTE_TLS_CERT, key: process.env.ENNOTE_TLS_KEY };
    try {
      process.env.ENNOTE_TLS_CERT = "/tls/cert.pem";
      process.env.ENNOTE_TLS_KEY = "/tls/key.pem";
      expect(launcher.serviceURL("0.0.0.0", "45131")).toBe("https://127.0.0.1:45131");
      // Half a pair is not TLS: ennogate refuses to start, so neither may the URL.
      process.env.ENNOTE_TLS_KEY = "";
      expect(launcher.serviceURL("0.0.0.0", "45131")).toBe("http://127.0.0.1:45131");
    } finally {
      if (previous.cert === undefined) delete process.env.ENNOTE_TLS_CERT;
      else process.env.ENNOTE_TLS_CERT = previous.cert;
      if (previous.key === undefined) delete process.env.ENNOTE_TLS_KEY;
      else process.env.ENNOTE_TLS_KEY = previous.key;
    }
  });

  // Regression: the probe used to be http-only, so `ennote start` with TLS killed
  // the gate it had just launched once the 45s readiness window expired.
  it("probes a TLS gate over https and accepts its self-signed certificate", async () => {
    const { calls, restore } = stubHealthTransport(https, 200, '{"status":"ok"}');
    const plain = vi.spyOn(http, "get");
    try {
      await expect(launcher.healthCheck("https://127.0.0.1:45131")).resolves.toBe(true);
      expect(calls).toHaveLength(1);
      expect(calls[0].url).toBe("https://127.0.0.1:45131/api/health");
      expect(calls[0].options).toEqual({ rejectUnauthorized: false });
      expect(plain).not.toHaveBeenCalled();
    } finally {
      restore();
      plain.mockRestore();
    }
  });

  it("still probes a plaintext gate over http and reports an unhealthy answer", async () => {
    const { calls, restore } = stubHealthTransport(http, 503, "{}");
    const secure = vi.spyOn(https, "get");
    try {
      await expect(launcher.healthCheck("http://127.0.0.1:45131")).resolves.toBe(false);
      expect(calls[0].url).toBe("http://127.0.0.1:45131/api/health");
      expect(secure).not.toHaveBeenCalled();
    } finally {
      restore();
      secure.mockRestore();
    }
  });

  it("uses the same authentication file as ennogate", () => {
    expect(launcher.statePaths("/home/ennote")).toEqual({
      state: "/home/ennote/ennote-state.json",
      log: "/home/ennote/logs/ennote.log",
      auth: "/home/ennote/config/auth.json",
    });
  });

  it("parses SHA256SUMS and rejects a mismatched digest", () => {
    const sums = [
      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  ennogate-linux-x64",
      "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb  ennoworker-darwin-arm64",
    ].join("\n");
    expect(launcher.parseSHA256SUMS(sums, "ennogate-linux-x64")).toBe("a".repeat(64));
    expect(launcher.parseSHA256SUMS(sums, "ennoworker-darwin-arm64")).toBe("b".repeat(64));
    expect(() => launcher.parseSHA256SUMS(sums, "missing")).toThrow("no entry");
    const tmp = resolve(root, "tests/unit/checksum-fixture.bin");
    require("node:fs").writeFileSync(tmp, "payload");
    expect(() => launcher.verifyFileSHA256(tmp, "a".repeat(64))).toThrow("checksum mismatch");
    launcher.verifyFileSHA256(tmp, launcher.fileSHA256(tmp));
    require("node:fs").unlinkSync(tmp);
  });

  it("fails clearly when packaged runtime files are absent", () => {
    expect(() => launcher.validateRuntime({
      gate: "/missing/ennogate",
      worker: "/missing/ennoworker",
      staticDir: "/missing/out",
    })).toThrow("Missing ennogate binary");
  });

  it("reports help and package version without starting services", () => {
    const help = execFileSync(process.execPath, [resolve(root, "bin/ennote.js"), "--help"], { encoding: "utf8" });
    expect(help).toContain("Start the ennogate service");
    expect(help).toContain("--lan");
    expect(help).toContain("0.0.0.0");
    expect(help).not.toContain("Next.js");
    const pkg = require(resolve(root, "package.json")) as { version: string };
    const version = execFileSync(process.execPath, [resolve(root, "bin/ennote.js"), "--version"], { encoding: "utf8" });
    expect(version.trim()).toBe(pkg.version);
  });
});

// stubHealthTransport replaces one transport's get() with an in-memory response,
// so the probe's scheme, path and TLS options can be pinned without a certificate
// or a listening socket.
function stubHealthTransport(transport: typeof http | typeof https, statusCode: number, body: string) {
  const calls: Array<{ url: string; options: unknown }> = [];
  const spy = vi.spyOn(transport, "get").mockImplementation(((
    url: string,
    options: unknown,
    callback: (response: EventEmitter & { statusCode: number; setEncoding: () => void }) => void,
  ) => {
    calls.push({ url: String(url), options });
    const response = Object.assign(new EventEmitter(), {
      statusCode,
      setEncoding: () => {},
    });
    const request = Object.assign(new EventEmitter(), {
      setTimeout: () => {},
      destroy: () => {},
    });
    callback(response);
    queueMicrotask(() => {
      response.emit("data", body);
      response.emit("end");
    });
    return request;
  }) as unknown as typeof http.get);
  return { calls, restore: () => spy.mockRestore() };
}
