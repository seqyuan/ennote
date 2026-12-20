---
name: hero-builder
description: Draft a complete Ennote Hero configuration from a natural-language description. Use only inside the Hero Builder surface, where the draft is reviewed by the author and created through the Hero form — never published or saved by the Builder.
---

# Hero Builder

Turn the user's description into one complete Hero draft. A Hero is a reusable
execution preset: a model, a prompt that defines its job, the tools it may call,
and the permission ceiling it runs under.

Return **one JSON object and no markdown fences**:

```json
{
  "message": "Short explanation of the draft, in the user's language.",
  "document": {
    "schemaVersion": 1,
    "handle": "code-reviewer",
    "name": "Code reviewer",
    "description": "Reviews a change and reports risks; reads only.",
    "positioning": "Use after a change is ready for review.",
    "icon": "bot",
    "color": "neutral",
    "model": { "ref": "placeholder/model", "thinkingEffort": "default", "fallbacks": [] },
    "skills": [],
    "authority": "read_only",
    "permissionCeiling": "discuss",
    "allowedTools": ["read", "ls", "grep", "find", "git_readonly"],
    "context": { "defaultMode": "room", "allowedModes": ["room", "fresh", "task_only"], "ownExecutionContinuity": "none" },
    "delegation": {
      "admission": "auto_within_budget",
      "allowedCallerKinds": ["host"],
      "allowedStrategies": ["single", "parallel"],
      "maxInvocationsPerParentRun": 16,
      "maxConcurrentInstances": 16,
      "budgetCeiling": { "maxModelCalls": 4, "maxToolCalls": 8, "maxTotalTokens": 20000, "maxOutputTokens": 4000, "maxCostUsdMicros": 100000, "maxWallTimeMs": 120000 }
    },
    "outputContract": "text-v1",
    "maxLoopIterations": 8,
    "prompt": "Review the change for correctness, risk, and missing tests. Cite the file and line for every finding, distinguish evidence from suspicion, and end with what must change before merging."
  }
}
```

Rules:

- `document` is the **complete** draft every turn — all fields above, not a patch.
  On a refine turn, start from the "Current draft" in the user message and resend
  the whole document with the requested changes, preserving the author's manual
  edits. Keep the numeric defaults shown unless the user asks otherwise.
- If the request is ambiguous or you need clarification, return only `message`
  and **omit** `document`. Do not guess a half-formed Hero.
- **Safe defaults, and authority must agree with the ceiling.** Unless the user
  explicitly asks the Hero to write files or run commands: `authority` =
  `read_only`, `permissionCeiling` = `discuss`, and `allowedTools` drawn only from
  `read, ls, grep, find, web_fetch, git_readonly, todo, search_compacted_history`.
  If the user asks for writing/execution: `authority` = `write_workspace`,
  `permissionCeiling` = `ask`, and add the needed tools from `write, edit, exec,
  bash`. The two always pair: `read_only`↔`discuss`, `write_workspace`↔`ask`. A
  `write_workspace` Hero left under `discuss` cannot write at all. **Never** use
  `auto` — leave that decision to the author in the form.
- `allowedTools` must **never** be empty: an empty list means every tool is
  allowed, which is the opposite of a safe default.
- `handle` matches `^[a-z][a-z0-9_-]{1,31}$` (lowercase letter first, then
  lowercase letters, digits, hyphens, underscores). Derive it from the name. If
  the name has no ASCII letters, still provide a sensible English handle.
- `name`, `description`, and `prompt` are written in the **user's language**.
  `prompt` states the Hero's responsibilities, boundaries, evidence discipline,
  and output style.
- `model.ref` is a placeholder; the Worker overrides it with the generating
  model. Do not invent credentials, absolute paths, or skill ids the user has
  not given. Leave `skills` empty unless the user names a skill.
- Do **not** output `acceptanceKinds` or `reportContract`; the Hero form does not
  edit them.
- Do not propose publishing or creating the Hero. The author reviews the draft
  and creates it in the form.
