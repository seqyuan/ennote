"use client";

import { Archive } from "lucide-react";
import type { ModelProfile, PolicyProfile } from "@/components/settings/types";
import { useT } from "@/components/LocaleProvider";
import { confirmAction } from "@/components/ui/confirm";
import { useSettingsStatus } from "@/components/settings/SettingsStatus";
import { SettingsEmpty, SettingsList, SettingsRow, SettingsSection } from "@/components/settings/SettingsPrimitives";
import { PolicyConfigEditor } from "@/components/settings/PolicyConfigEditor";
import type { StructuredPolicyKind } from "@/lib/policy-config";
import { apiFetch } from "@/lib/worker-api.client";

const policySections: Array<{ kind: StructuredPolicyKind; titleKey: string; descriptionKey: string }> = [
  { kind: "tool", titleKey: "settings.policies.tool.title", descriptionKey: "settings.policies.tool.description" },
  { kind: "turn", titleKey: "settings.policies.turn.title", descriptionKey: "settings.policies.turn.description" },
  { kind: "vision", titleKey: "settings.policies.vision.title", descriptionKey: "settings.policies.vision.description" },
];

export function PoliciesSettings({ policies, models, refresh, setError }: {
  policies: PolicyProfile[];
  models: ModelProfile[];
  refresh: () => Promise<void>;
  setError: (value: string | null) => void;
}) {
  const { markSaving, markSaved } = useSettingsStatus();
  const t = useT();

  // The editor owns the config object; this layer only submits it to the
  // existing create endpoint and reports the Worker's answer.
  async function createPolicy(name: string, kind: StructuredPolicyKind, config: Record<string, unknown>): Promise<boolean> {
    markSaving();
    try {
      await apiFetch("/v1/policy-profiles", { method: "POST", body: JSON.stringify({ name, kind, config }) });
      setError(null);
      await refresh();
      markSaved();
      return true;
    } catch (reason) {
      setError((reason as Error).message);
      return false;
    }
  }

  async function setDefault(policyId: string) {
    markSaving();
    try {
      await apiFetch(`/v1/policy-profiles/${encodeURIComponent(policyId)}/default`, { method: "PUT" });
      setError(null);
      await refresh();
      markSaved();
    } catch (reason) {
      setError((reason as Error).message);
    }
  }

  async function deactivate(policy: PolicyProfile) {
    if (!(await confirmAction({
      title: t("settings.policies.deactivateConfirm.title", { name: policy.name, version: String(policy.version) }),
      description: t("settings.policies.deactivateConfirm.description"),
      confirmLabel: t("settings.policies.deactivateConfirm.confirm"),
      tone: "danger",
    }))) return;
    markSaving();
    try {
      await apiFetch(`/v1/policy-profiles/${encodeURIComponent(policy.id)}`, { method: "DELETE" });
      setError(null);
      await refresh();
      markSaved();
    } catch (reason) {
      setError((reason as Error).message);
    }
  }

  return <section className="settings-tab-section" aria-labelledby="settings-policies-heading">
    <header><h2 id="settings-policies-heading">{t("settings.policies.title")}</h2>
      <p>{t("settings.policies.desc")}</p></header>
    {policySections.map(section => <PolicySection key={section.kind} kind={section.kind}
      title={t(section.titleKey)} description={t(section.descriptionKey)} policies={policies} models={models}
      onCreate={createPolicy} onDefault={setDefault} onDeactivate={deactivate} />)}
  </section>;
}

function PolicySection({ kind, title, description, policies, models, onCreate, onDefault, onDeactivate }: {
  kind: StructuredPolicyKind;
  title: string;
  description: string;
  policies: PolicyProfile[];
  models: ModelProfile[];
  onCreate: (name: string, kind: StructuredPolicyKind, config: Record<string, unknown>) => Promise<boolean>;
  onDefault: (policyId: string) => Promise<void>;
  onDeactivate: (policy: PolicyProfile) => Promise<void>;
}) {
  const t = useT();
  const versions = policies.filter(policy => policy.kind === kind);

  return <SettingsSection title={title} description={description}>
    <PolicyConfigEditor kind={kind} models={models} onCreate={(name, config) => onCreate(name, kind, config)} />
    <SettingsList>
      {versions.length === 0 && <SettingsEmpty>{t("settings.policies.empty")}</SettingsEmpty>}
      {versions.map(policy => <SettingsRow
        key={policy.id}
        title={policy.name}
        meta={`v${policy.version} · ${String(policy.config.mode ?? "configured")}`}
        actions={<>
          <button className="secondary-btn" disabled={policy.status !== "active"} onClick={() => onDefault(policy.id)}>{t("settings.policies.useAsDefault")}</button>
          <button className="secondary-btn" type="button" disabled={policy.status !== "active"}
            title={t("settings.policies.deactivate")} aria-label={t("settings.policies.deactivateAria", { name: policy.name, version: String(policy.version) })}
            onClick={() => onDeactivate(policy)}><Archive size={14} aria-hidden="true" /></button>
        </>}
      />)}
    </SettingsList>
  </SettingsSection>;
}