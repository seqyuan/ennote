"use client";

import { useState, type FormEvent } from "react";
import { useT } from "@/components/LocaleProvider";
import type { ModelProfile } from "@/components/settings/types";
import {
  KNOWN_TOOL_NAMES, POLICY_MODES, asStringArray, defaultPolicyConfig,
  parseListText, policyConfigToText, validatePolicyConfig,
  type PolicyConfigError, type StructuredPolicyKind,
} from "@/lib/policy-config";

/** Mode labels per kind. The values themselves are the Worker's legal modes
 *  (lib/policy-config.ts mirrors internal/store/policies.go). */
const MODE_LABEL_KEYS: Record<StructuredPolicyKind, Record<string, string>> = {
  tool: {
    allow_existing_behavior: "settings.policies.tool.mode.allowExisting",
    restricted: "settings.policies.tool.mode.restricted",
    discuss: "settings.policies.tool.mode.discuss",
    ask: "settings.policies.tool.mode.ask",
    auto: "settings.policies.tool.mode.auto",
  },
  turn: {
    fixed_model: "settings.policies.turn.mode.fixedModel",
    context_upgrade: "settings.policies.turn.mode.contextUpgrade",
  },
  vision: {
    reject: "settings.policies.vision.mode.reject",
    route: "settings.policies.vision.mode.route",
    describe: "settings.policies.vision.mode.describe",
  },
};

/**
 * The structured editor for one policy kind. A single config object is the
 * source of truth: structured controls patch it, and the advanced JSON view
 * is a synchronized view of the same object — a structured edit re-renders
 * the JSON, a valid JSON edit replaces the object, and an invalid JSON draft
 * shows its error and blocks submit (the last valid config is kept, never
 * silently submitted). Field names the structured controls do not cover
 * survive in the object and stay editable through the JSON view.
 */
export function PolicyConfigEditor({ kind, models, onCreate }: {
  kind: StructuredPolicyKind;
  models: ModelProfile[];
  onCreate: (name: string, config: Record<string, unknown>) => Promise<boolean>;
}) {
  const t = useT();
  const [name, setName] = useState("");
  const [config, setConfig] = useState<Record<string, unknown>>(() => defaultPolicyConfig(kind));
  const [jsonText, setJsonText] = useState(() => policyConfigToText(defaultPolicyConfig(kind)));
  const [jsonError, setJsonError] = useState<PolicyConfigError | null>(null);
  // The executables input keeps its own draft text so typing a comma is not
  // eaten by a parse→join round trip; the config always holds the parsed list.
  const [executablesText, setExecutablesText] = useState(() => asStringArray(defaultPolicyConfig(kind).allowedExecutables).join(", "));

  function applyStructured(patch: Record<string, unknown>) {
    const next = { ...config, ...patch };
    setConfig(next);
    setJsonText(policyConfigToText(next));
    // A structured edit supersedes an invalid JSON draft: the draft never was
    // a config, and the object the controls show is what will be submitted.
    setJsonError(null);
  }

  function onJsonChange(text: string) {
    setJsonText(text);
    const error = validatePolicyConfig(text);
    setJsonError(error);
    if (!error && text.trim() !== "") {
      const parsed = JSON.parse(text) as Record<string, unknown>;
      setConfig(parsed);
      setExecutablesText(asStringArray(parsed.allowedExecutables).join(", "));
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (jsonError) return;
    const created = await onCreate(name, config);
    if (!created) return;
    const fresh = defaultPolicyConfig(kind);
    setName("");
    setConfig(fresh);
    setJsonText(policyConfigToText(fresh));
    setJsonError(null);
    setExecutablesText(asStringArray(fresh.allowedExecutables).join(", "));
  }

  const mode = String(config.mode ?? POLICY_MODES[kind][0]);
  const modeSelect = (
    <label>{t("settings.policies.mode")}
      <select name="mode" value={mode} onChange={(event) => applyStructured({ mode: event.target.value })}>
        {POLICY_MODES[kind].map((value) => <option key={value} value={value}>{t(MODE_LABEL_KEYS[kind][value])}</option>)}
      </select>
    </label>
  );

  return (
    <form className="settings-form policy-form" onSubmit={(event) => void submit(event)}>
      <label>{t("settings.policies.name")}<input name="name" required value={name} onChange={(event) => setName(event.target.value)} /></label>
      {modeSelect}

      {kind === "tool" && <ToolFields config={config} executablesText={executablesText}
        onExecutablesText={(text) => { setExecutablesText(text); applyStructured({ allowedExecutables: parseListText(text) }); }}
        apply={applyStructured} />}
      {kind === "turn" && <TurnFields config={config} models={models} apply={applyStructured} />}
      {kind === "vision" && <VisionFields config={config} models={models} mode={mode} apply={applyStructured} />}

      <details className="settings-models-customized">
        <summary className="settings-models-customized-summary">{t("settings.policies.advanced")}</summary>
        <div className="settings-models-customized-body">
          <label>{t("settings.policies.config")}
            <textarea name="config" className="policy-json-textarea" value={jsonText}
              aria-invalid={jsonError ? true : undefined}
              onChange={(event) => onJsonChange(event.target.value)} />
          </label>
          {jsonError && <p className="settings-field-error" role="alert">{t(jsonError.key, jsonError.params)}</p>}
        </div>
      </details>
      <button type="submit" disabled={jsonError !== null}>{t("settings.policies.createVersion")}</button>
    </form>
  );
}

function ToolFields({ config, executablesText, onExecutablesText, apply }: {
  config: Record<string, unknown>;
  executablesText: string;
  onExecutablesText: (text: string) => void;
  apply: (patch: Record<string, unknown>) => void;
}) {
  const t = useT();
  const allowedTools = asStringArray(config.allowedTools);
  const toggleTool = (tool: string) => apply({
    allowedTools: allowedTools.includes(tool) ? allowedTools.filter((item) => item !== tool) : [...allowedTools, tool],
  });
  return <>
    <div className="settings-models-field">
      <span className="settings-models-fieldlabel">{t("settings.policies.tool.allowedTools")}</span>
      <div className="settings-chip-row">
        {KNOWN_TOOL_NAMES.map((tool) => (
          <button key={tool} type="button" className="settings-chip" aria-pressed={allowedTools.includes(tool)}
            onClick={() => toggleTool(tool)}>{tool}</button>
        ))}
      </div>
      <p className="settings-models-hint">{t("settings.policies.tool.allowedToolsHint")}</p>
    </div>
    <label>{t("settings.policies.tool.allowedExecutables")}
      <input name="allowedExecutables" value={executablesText} placeholder={t("settings.policies.tool.executablesPlaceholder")}
        onChange={(event) => onExecutablesText(event.target.value)} />
    </label>
    <label>{t("settings.policies.tool.maxTimeout")}
      <input name="maxTimeoutSeconds" type="number" min="0" step="1" value={String(config.maxTimeoutSeconds ?? 0)}
        onChange={(event) => apply({ maxTimeoutSeconds: event.target.value === "" ? 0 : Number(event.target.value) })} />
    </label>
  </>;
}

function TurnFields({ config, models, apply }: {
  config: Record<string, unknown>;
  models: ModelProfile[];
  apply: (patch: Record<string, unknown>) => void;
}) {
  const t = useT();
  const candidates = asStringArray(config.candidateModelProfileIds);
  const toggleCandidate = (id: string) => apply({
    candidateModelProfileIds: candidates.includes(id) ? candidates.filter((item) => item !== id) : [...candidates, id],
  });
  return <>
    <label>{t("settings.policies.turn.threshold")}
      <input name="threshold" type="number" min="0.01" max="0.99" step="0.01" required
        value={String(config.threshold ?? 0.7)}
        onChange={(event) => apply({ threshold: event.target.value === "" ? 0 : Number(event.target.value) })} />
    </label>
    <div className="settings-models-field">
      <span className="settings-models-fieldlabel">{t("settings.policies.turn.candidates")}</span>
      {models.length === 0
        ? <p className="settings-models-hint">{t("settings.policies.turn.candidatesEmpty")}</p>
        : <div className="settings-check-list">
          {models.map((model) => (
            <label key={model.id}>
              <input type="checkbox" checked={candidates.includes(model.id)} onChange={() => toggleCandidate(model.id)} />
              {model.displayName || model.modelName}
            </label>
          ))}
        </div>}
    </div>
  </>;
}

function VisionFields({ config, models, mode, apply }: {
  config: Record<string, unknown>;
  models: ModelProfile[];
  mode: string;
  apply: (patch: Record<string, unknown>) => void;
}) {
  const t = useT();
  return <>
    {mode === "describe" && (
      <label>{t("settings.policies.vision.descriptorModel")}
        <select name="descriptorModelProfileId" required value={String(config.descriptorModelProfileId ?? "")}
          onChange={(event) => apply({ descriptorModelProfileId: event.target.value })}>
          <option value="">{t("settings.policies.vision.descriptorPlaceholder")}</option>
          {models.map((model) => <option key={model.id} value={model.id}>{model.displayName || model.modelName}</option>)}
        </select>
      </label>
    )}
    <div className="settings-field-grid">
      <label>{t("settings.policies.vision.maxImageBytes")}
        <input name="maxImageBytes" type="number" min="0" step="1" value={String(config.maxImageBytes ?? 0)}
          onChange={(event) => apply({ maxImageBytes: event.target.value === "" ? 0 : Number(event.target.value) })} />
      </label>
      <label>{t("settings.policies.vision.maxPixels")}
        <input name="maxPixels" type="number" min="0" step="1" value={String(config.maxPixels ?? 0)}
          onChange={(event) => apply({ maxPixels: event.target.value === "" ? 0 : Number(event.target.value) })} />
      </label>
    </div>
  </>;
}