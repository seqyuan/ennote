import type { Translator } from "./messages";

export type DisplayRiskClass = "read_only" | "local_write" | "shell" | "external" | "delegation" | "sensitive";
export type ToolActivityState = "pending" | "running" | "completed" | "failed" | "rejected" | "interrupted";

const readOnlyTools = new Set(["read", "ls", "list", "grep", "search", "find", "search_compacted_history", "todo", "ask_user"]);
const writeTools = new Set(["write", "edit", "publish_artifact"]);
const shellTools = new Set(["bash", "exec"]);
const externalTools = new Set(["http", "http_request", "fetch", "web_search", "web_fetch"]);
const secretKey = /api[_-]?key|token|secret|password|credential|authorization|cookie/i;

export interface ToolSummary {
  label: string;
  target: string;
  detail?: string;
}

export function classifyDisplayRisk(toolName: string): DisplayRiskClass {
  const name = toolName.toLowerCase();
  if (readOnlyTools.has(name)) return "read_only";
  if (writeTools.has(name)) return "local_write";
  if (shellTools.has(name)) return "shell";
  if (externalTools.has(name)) return "external";
  if (name === "delegate_tasks" || name === "delegate_heroes") return "delegation";
  return "sensitive";
}

export function redactToolArguments(value: unknown, depth = 0): unknown {
  if (depth > 8) return "[nested value omitted]";
  if (Array.isArray(value)) return value.slice(0, 50).map(item => redactToolArguments(item, depth + 1));
  if (!value || typeof value !== "object") return value;
  return Object.fromEntries(Object.entries(value as Record<string, unknown>).slice(0, 80).map(([key, item]) => [
    key,
    secretKey.test(key) ? "[redacted]" : redactToolArguments(item, depth + 1),
  ]));
}

export function summarizeToolCall(toolName: string, rawArguments: unknown, t: Translator): ToolSummary {
  const args = objectArguments(redactToolArguments(rawArguments));
  const path = stringValue(args.path ?? args.filePath ?? args.directory ?? args.cwd);
  switch (toolName.toLowerCase()) {
    case "read": {
      const offset = numberValue(args.offset);
      const limit = numberValue(args.limit);
      const detail = offset !== undefined && limit !== undefined ? t("conversation.tool.lineRange", { from: offset, to: offset + limit - 1 }) : undefined;
      return { label: t("conversation.tool.readFile"), target: path || t("conversation.tool.workspaceFile"), detail };
    }
    case "ls":
    case "list":
      return { label: t("conversation.tool.listDirectory"), target: path || t("conversation.tool.workspace") };
    case "grep":
    case "search":
      return { label: t("conversation.tool.searchText"), target: stringValue(args.query ?? args.pattern) || t("conversation.tool.search"), detail: path || undefined };
    case "find":
      return { label: t("conversation.tool.findFiles"), target: stringValue(args.pattern ?? args.name) || t("conversation.tool.files"), detail: path || undefined };
    case "write":
      return { label: t("conversation.tool.writeFile"), target: path || t("conversation.tool.workspaceFile"), detail: contentSize(args.content, t) };
    case "edit":
      return { label: t("conversation.tool.editFile"), target: path || t("conversation.tool.workspaceFile"), detail: contentSize(args.newText ?? args.replacement, t) };
    case "publish_artifact":
      return { label: t("conversation.tool.publishArtifact"), target: stringValue(args.name) || path || t("conversation.tool.workspaceFile") };
    case "bash":
    case "exec":
      return { label: t("conversation.tool.runCommand"), target: oneLine(stringValue(args.command ?? args.cmd) || t("conversation.tool.shellCommand"), 180), detail: path || undefined };
    case "web_fetch":
      return { label: t("conversation.tool.fetchExternalPage"), target: oneLine(stringValue(args.url) || t("conversation.tool.externalUrl"), 180) };
    case "http":
    case "http_request":
    case "fetch":
      return { label: t("conversation.tool.externalRequest"), target: oneLine(stringValue(args.url) || t("conversation.tool.externalService"), 180) };
    case "search_compacted_history":
      return { label: t("conversation.tool.searchCompactedHistory"), target: oneLine(stringValue(args.query) || t("conversation.tool.sessionHistory"), 180) };
    case "ask_user": {
      const questions = Array.isArray(args.questions) ? args.questions : [];
      return {
        label: t("conversation.tool.askUser"),
        target: t(questions.length === 1 ? "conversation.tool.questionCountOne" : "conversation.tool.questionCountOther", { count: questions.length }),
      };
    }
    case "delegate_tasks":
    case "delegate_heroes": { // legacy alias stays readable in history
      const tasks = Array.isArray(args.tasks)
        ? args.tasks
        : (Array.isArray(args.delegations) ? args.delegations : []);
      const heroes = tasks.map(item => objectArguments(item))
        .map(item => stringValue(item.role ?? item.heroHandle)).filter(Boolean);
      return {
        label: t("conversation.tool.delegateTasks"),
        target: t(tasks.length === 1 ? "conversation.tool.taskCountOne" : "conversation.tool.taskCountOther", { count: tasks.length }),
        detail: heroes.length ? heroes.map(handle => `@${handle}`).join(", ") : undefined,
      };
    }
    case "todo": {
      const todos = Array.isArray(rawArguments && typeof rawArguments === "object" && "todos" in (rawArguments as Record<string, unknown>) ? (rawArguments as { todos: unknown[] }).todos : undefined) ? (rawArguments as { todos: unknown[] }).todos : [];
      const completed = todos.filter((item: unknown) => item && typeof item === "object" && (item as Record<string, unknown>).status === "completed").length;
      return { label: t("conversation.tool.updateTaskList"), target: t("conversation.tool.todoProgress", { completed, total: todos.length }) };
    }
    default: {
      // MCP tools expose as {server}__{remoteTool}. Split so the timeline
      // shows the server and the remote tool name independently.
      if (toolName.includes("__")) {
        const separator = toolName.indexOf("__");
        const server = toolName.slice(0, separator);
        const remote = toolName.slice(separator + 2);
        return { label: remote || toolName, target: `MCP · ${server}` };
      }
      return { label: toolName || t("conversation.tool.unknownTool"), target: t("conversation.tool.sensitiveToolCall") };
    }
  }
}

export function boundedToolOutput(value: string, limit: number, t: Translator): string {
  if (value.length <= limit) return value;
  return `${value.slice(0, limit)}\n${t("conversation.tool.omittedCharacters", { count: value.length - limit })}`;
}

export function defaultToolExpanded(risk: DisplayRiskClass, state: ToolActivityState): boolean {
  if (state !== "completed") return true;
  return risk !== "read_only";
}

function objectArguments(value: unknown): Record<string, unknown> {
  return value && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : {};
}

function stringValue(value: unknown): string {
  return typeof value === "string" ? value : "";
}

function numberValue(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

function contentSize(value: unknown, t: Translator): string | undefined {
  return typeof value === "string" ? t("conversation.tool.characterCount", { count: value.length.toLocaleString() }) : undefined;
}

function oneLine(value: string, limit: number): string {
  const normalized = value.replace(/\s+/g, " ").trim();
  return normalized.length <= limit ? normalized : `${normalized.slice(0, limit - 1)}…`;
}
