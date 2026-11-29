import { describe, expect, it } from "vitest";

import {
  boundedToolOutput,
  classifyDisplayRisk,
  defaultToolExpanded,
  redactToolArguments,
  summarizeToolCall,
} from "../../lib/tool-presentation";
import { translate } from "../../lib/messages";

const t = (key: string, params?: Record<string, string | number>) => translate("en", key, params);

describe("tool presentation", () => {
  it("classifies known tools and treats unknown tools as sensitive", () => {
    expect(classifyDisplayRisk("read")).toBe("read_only");
    expect(classifyDisplayRisk("todo")).toBe("read_only");
    expect(classifyDisplayRisk("write")).toBe("local_write");
    expect(classifyDisplayRisk("bash")).toBe("shell");
    expect(classifyDisplayRisk("http_request")).toBe("external");
    expect(classifyDisplayRisk("delegate_heroes")).toBe("delegation");
    expect(classifyDisplayRisk("unregistered_tool")).toBe("sensitive");
  });

  it("recursively redacts credential-like keys without changing safe values", () => {
    expect(redactToolArguments({
      path: "/workspace/data.csv",
      auth: { apiKey: "abc", nested: { password: "pw", value: 3 } },
      headers: { Authorization: "Bearer secret", Accept: "application/json" },
    })).toEqual({
      path: "/workspace/data.csv",
      auth: { apiKey: "[redacted]", nested: { password: "[redacted]", value: 3 } },
      headers: { Authorization: "[redacted]", Accept: "application/json" },
    });
  });

  it("creates concise summaries for file and shell tools", () => {
    expect(summarizeToolCall("read", { path: "/workspace/data.csv", offset: 20, limit: 40 }, t)).toMatchObject({
      label: "Read file", target: "/workspace/data.csv", detail: "lines 20-59",
    });
    expect(summarizeToolCall("bash", { command: "npm test -- tests/unit/tool-presentation.test.ts" }, t)).toMatchObject({
      label: "Run command", target: "npm test -- tests/unit/tool-presentation.test.ts",
    });
  });

  it("summarizes delegated Role tasks", () => {
    expect(summarizeToolCall("delegate_tasks", { tasks: [
      { role: "explorer", goal: "Inspect files" },
      { role: "reviewer", goal: "Review findings" },
    ] }, t)).toEqual({
      label: "Delegate tasks", target: "2 tasks", detail: "@explorer, @reviewer",
    });
  });

  it("still summarizes legacy delegate_heroes calls", () => {
    expect(summarizeToolCall("delegate_heroes", { delegations: [
      { heroHandle: "explorer", assignment: "Inspect files" },
      { heroHandle: "reviewer", assignment: "Review findings" },
    ] }, t)).toEqual({
      label: "Delegate tasks", target: "2 tasks", detail: "@explorer, @reviewer",
    });
  });

  it("classifies and summarizes todo tool calls", () => {
    expect(summarizeToolCall("todo", {
      todos: [
        { content: "inspect data", status: "completed" },
        { content: "write report", status: "in_progress" },
      ],
    }, t)).toMatchObject({
      label: "Update task list",
      target: "1/2 completed",
    });
    expect(summarizeToolCall("todo", { todos: [] }, t)).toMatchObject({
      label: "Update task list",
      target: "0/0 completed",
    });
    expect(summarizeToolCall("todo", {
      todos: [
        { content: "a", status: "completed" },
        { content: "b", status: "completed" },
        { content: "c", status: "completed" },
      ],
    }, t)).toMatchObject({
      label: "Update task list",
      target: "3/3 completed",
    });
    expect(classifyDisplayRisk("todo")).toBe("read_only");
  });

  it("treats ask_user as a normal read-only conversation tool", () => {
    expect(classifyDisplayRisk("ask_user")).toBe("read_only");
    expect(summarizeToolCall("ask_user", {
      questions: [{ id: "scope", prompt: "Which samples?" }, { id: "depth", prompt: "How deep?" }],
    }, t)).toEqual({ label: "Ask user", target: "2 questions" });
    expect(summarizeToolCall("ask_user", {}, t)).toEqual({ label: "Ask user", target: "0 questions" });
  });

  it("bounds long output and uses risk and state for default disclosure", () => {
    expect(boundedToolOutput("x".repeat(50), 20, t)).toBe("xxxxxxxxxxxxxxxxxxxx\n[30 characters omitted]");
    expect(defaultToolExpanded("read_only", "completed")).toBe(false);
    expect(defaultToolExpanded("local_write", "completed")).toBe(true);
    expect(defaultToolExpanded("read_only", "failed")).toBe(true);
    expect(defaultToolExpanded("shell", "running")).toBe(true);
  });
});

describe("MCP tool presentation", () => {
  it("splits {server}__{tool} into server and remote label", () => {
    expect(summarizeToolCall("pubmed__search_articles", { query: "cancer" }, t)).toMatchObject({
      label: "search_articles",
      target: "MCP · pubmed",
    });
    expect(summarizeToolCall("geo__geocode", {}, t)).toMatchObject({
      label: "geocode",
      target: "MCP · geo",
    });
  });

  it("falls back for non-MCP unknown tools", () => {
    expect(summarizeToolCall("something_new", {}, t)).toMatchObject({
      label: "something_new",
    });
  });
});
