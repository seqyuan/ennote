"use client";

import { useState, type FormEvent, type ReactNode } from "react";
import { X } from "lucide-react";
import { useT } from "@/components/LocaleProvider";
import type { ModelProfile, PolicyProfile } from "@/components/settings/types";
import { SettingsSection } from "@/components/settings/SettingsPrimitives";
import {
  COMPACTION_MODES, buildCompactionConfig, defaultCompactionForm, visibleCompactionGroups,
  type CompactionFormState, type CompactionMode, type CompactionModelOverride,
} from "@/lib/compaction-config";

const MODE_LABEL_KEYS: Record<CompactionMode, string> = {
  disabled: "settings.context.mode.disabled",
  manual_only: "settings.context.mode.manualOnly",
  manual_and_auto: "settings.context.mode.manualAndAuto",
};

/**
 * The compaction version editor. The mode decides which field groups are
 * disclosed (lib/compaction-config.ts maps mode → groups from the Worker's
 * runtime behavior); hidden fields keep their values and the submitted config
 * is the same full object the previous all-fields form sent.
 */
export function CompactionPolicyEditor({ policies, models, onCreate, onDefault }: {
  policies: PolicyProfile[];
  models: ModelProfile[];
  onCreate: (name: string, config: Record<string, unknown>) => Promise<boolean>;
  onDefault: (policyId: string) => Promise<void>;
}) {
  const t = useT();
  const [name, setName] = useState("");
  const [form, setForm] = useState<CompactionFormState>(defaultCompactionForm);
  const [modelPolicies, setModelPolicies] = useState<CompactionModelOverride[]>([]);
  const groups = visibleCompactionGroups(form.mode);

  const set = <K extends keyof CompactionFormState>(key: K, value: CompactionFormState[K]) =>
    setForm((current) => ({ ...current, [key]: value }));
  const addOverride = () => setModelPolicies((current) => [...current, { modelProfileId: "" }]);
  const removeOverride = (index: number) => setModelPolicies((current) => current.filter((_, i) => i !== index));
  const updateOverride = (index: number, patch: Partial<CompactionModelOverride>) =>
    setModelPolicies((current) => current.map((row, i) => (i === index ? { ...row, ...patch } : row)));

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    // A refused create keeps every field; values clear only once the Worker
    // accepted the version.
    const created = await onCreate(name, buildCompactionConfig(form, modelPolicies));
    if (!created) return;
    setName("");
    setForm(defaultCompactionForm());
    setModelPolicies([]);
  }

  return <SettingsSection title={t("settings.context.editorTitle")} description={t("settings.context.editorDescription")}>
    <form className="settings-form compaction-form" onSubmit={(event) => void submit(event)}>
      <label>{t("settings.context.name")}<input name="name" required value={name} onChange={(event) => setName(event.target.value)} /></label>
      <label>{t("settings.context.mode")}<select name="mode" value={form.mode} onChange={(event) => set("mode", event.target.value as CompactionMode)}>
        {COMPACTION_MODES.map((mode) => <option key={mode} value={mode}>{t(MODE_LABEL_KEYS[mode])}</option>)}
      </select></label>
      {form.mode === "disabled" && <p className="settings-models-hint">{t("settings.context.disabledHint")}</p>}

      {groups.trigger && (
        <fieldset className="settings-fieldset">
          <legend>{t("settings.context.group.trigger")}</legend>
          <div className="settings-field-grid">
            <NumberField label={t("settings.context.triggerRatio")} name="triggerRatio" min="0.01" max="0.99" step="0.01"
              value={form.triggerRatio} onChange={(value) => set("triggerRatio", value)} />
          </div>
        </fieldset>
      )}

      {groups.tail && (
        <fieldset className="settings-fieldset">
          <legend>{t("settings.context.group.tail")}</legend>
          <div className="settings-field-grid">
            <NumberField label={t("settings.context.recentTurns")} name="keepRecentTurns" min="1" step="1"
              value={form.keepRecentTurns} onChange={(value) => set("keepRecentTurns", value)} />
            <NumberField label={t("settings.context.tailRatio")} name="tailTokenRatio" min="0.01" max="0.99" step="0.01"
              value={form.tailTokenRatio} onChange={(value) => set("tailTokenRatio", value)} />
            <NumberField label={t("settings.context.tailMinimum")} name="tailMinTokens" min="1" step="1"
              value={form.tailMinTokens} onChange={(value) => set("tailMinTokens", value)} />
            <NumberField label={t("settings.context.tailMaximum")} name="tailMaxTokens" min="1" step="1"
              value={form.tailMaxTokens} onChange={(value) => set("tailMaxTokens", value)} />
          </div>
        </fieldset>
      )}

      {groups.summary && (
        <fieldset className="settings-fieldset">
          <legend>{t("settings.context.group.summary")}</legend>
          <div className="settings-field-grid">
            <NumberField label={t("settings.context.summaryInputRatio")} name="summaryInputRatio" min="0.01" max="0.99" step="0.01"
              value={form.summaryInputRatio} onChange={(value) => set("summaryInputRatio", value)} />
            <NumberField label={t("settings.context.summaryOutput")} name="summaryMaxOutputTokens" min="1" step="1"
              value={form.summaryMaxOutputTokens} onChange={(value) => set("summaryMaxOutputTokens", value)} />
          </div>
          <label>{t("settings.context.summaryModel")}<select name="compactionModelProfileId" value={form.compactionModelProfileId}
            onChange={(event) => set("compactionModelProfileId", event.target.value)}>
            <option value="">{t("settings.context.useRunModel")}</option>
            {models.map(model => <option key={model.id} value={model.id}>{model.displayName || model.modelName}</option>)}
          </select></label>
          <div className="settings-switch-row">
            <Switch name="allowHistoryLookup" checked={form.allowHistoryLookup} onChange={(value) => set("allowHistoryLookup", value)}>
              {t("settings.context.allowHistoryLookup")}
            </Switch>
            <Switch name="includeReasoning" checked={form.includeReasoning} onChange={(value) => set("includeReasoning", value)}>
              {t("settings.context.includeReasoning")}
            </Switch>
          </div>
        </fieldset>
      )}

      {groups.recovery && (
        <fieldset className="settings-fieldset">
          <legend>{t("settings.context.group.recovery")}</legend>
          <div className="settings-field-grid">
            <NumberField label={t("settings.context.cooldownSeconds")} name="failureCooldownSeconds" min="0" step="1"
              value={form.failureCooldownSeconds} onChange={(value) => set("failureCooldownSeconds", value)} />
            <NumberField label={t("settings.context.ineffectiveRatio")} name="ineffectiveReclaimRatio" min="0" max="0.99" step="0.01"
              value={form.ineffectiveReclaimRatio} onChange={(value) => set("ineffectiveReclaimRatio", value)} />
            <NumberField label={t("settings.context.ineffectiveLimit")} name="ineffectiveLimit" min="1" step="1"
              value={form.ineffectiveLimit} onChange={(value) => set("ineffectiveLimit", value)} />
          </div>
          <div className="settings-switch-row">
            <Switch name="allowOverflowRecovery" checked={form.allowOverflowRecovery} onChange={(value) => set("allowOverflowRecovery", value)}>
              {t("settings.context.allowOverflowRecovery")}
            </Switch>
          </div>
        </fieldset>
      )}

      {groups.overrides && (
        <div className="settings-subsection compaction-model-policies">
          <header><h4>{t("settings.context.overridesTitle")}</h4><p>{t("settings.context.overridesDescription")}</p></header>
          {modelPolicies.map((row, index) => (
            <div key={index} className="model-policy-row">
              <select value={row.modelProfileId} onChange={(event) => updateOverride(index, { modelProfileId: event.target.value })} aria-label={t("settings.context.overrideModelAria", { index: String(index + 1) })}>
                <option value="">{t("settings.context.selectModel")}</option>
                {models.map((model) => <option key={model.id} value={model.id}>{model.displayName || model.modelName}</option>)}
              </select>
              <input type="number" step="0.01" min="0.01" max="0.99" placeholder={t("settings.context.triggerRatio")} value={row.triggerRatio ?? ""}
                onChange={(event) => updateOverride(index, { triggerRatio: event.target.value === "" ? undefined : Number(event.target.value) })} />
              <input type="number" step="1" min="1" placeholder={t("settings.context.overrideTailMax")} value={row.tailMaxTokens ?? ""}
                onChange={(event) => updateOverride(index, { tailMaxTokens: event.target.value === "" ? undefined : Number(event.target.value) })} />
              <input type="number" step="1" min="1" placeholder={t("settings.context.overrideSummaryOutput")} value={row.summaryMaxOutputTokens ?? ""}
                onChange={(event) => updateOverride(index, { summaryMaxOutputTokens: event.target.value === "" ? undefined : Number(event.target.value) })} />
              <button type="button" className="secondary-btn" onClick={() => removeOverride(index)} aria-label={t("settings.context.removeOverride", { index: String(index + 1) })}><X size={12} aria-hidden="true" /></button>
            </div>
          ))}
          <button type="button" className="secondary-btn" onClick={addOverride}>{t("settings.context.addOverride")}</button>
        </div>
      )}
      <button type="submit">{t("settings.context.createVersion")}</button>
    </form>
    <div className="settings-list">{policies.filter(policy => policy.kind === "compaction").map(policy => <div className="settings-row" key={policy.id}>
      <div><strong>{policy.name}</strong><span>v{policy.version} · {String(policy.config.mode ?? "configured")}</span></div>
      <button className="secondary-btn" disabled={policy.status !== "active"} onClick={() => onDefault(policy.id)}>{t("settings.context.useAsDefault")}</button>
    </div>)}</div>
  </SettingsSection>;
}

function NumberField({ label, name, value, onChange, min, max, step }: {
  label: string;
  name: string;
  value: string;
  onChange: (value: string) => void;
  min?: string;
  max?: string;
  step?: string;
}) {
  return <label>{label}
    <input name={name} type="number" required min={min} max={max} step={step} value={value}
      onChange={(event) => onChange(event.target.value)} />
  </label>;
}

/** A native checkbox under a drawn track: label/checked semantics stay native
 *  (getByLabel + toBeChecked keep working), the look matches the dialog. */
function Switch({ name, checked, onChange, children }: {
  name: string;
  checked: boolean;
  onChange: (value: boolean) => void;
  children: ReactNode;
}) {
  return <label className="settings-switch">
    <input type="checkbox" name={name} checked={checked} onChange={(event) => onChange(event.target.checked)} />
    <span className="settings-switch-track" aria-hidden="true" />
    <span>{children}</span>
  </label>;
}