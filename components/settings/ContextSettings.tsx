"use client";

import { useEffect, useState, useCallback } from "react";
import { useT } from "@/components/LocaleProvider";
import type { ModelProfile, PolicyProfile, Session, StandingApproval } from "@/components/settings/types";
import { apiFetch } from "@/lib/worker-api.client";
import { useSettingsStatus } from "@/components/settings/SettingsStatus";
import { SettingsList, SettingsRow, SettingsSection } from "@/components/settings/SettingsPrimitives";
import { CompactionPolicyEditor } from "@/components/settings/CompactionPolicyEditor";

export function ContextSettings({ policies, models, session, refresh, setError, onSessionUpdated }: {
  policies: PolicyProfile[];
  models: ModelProfile[];
  session?: Session;
  refresh: () => Promise<void>;
  setError: (value: string | null) => void;
  onSessionUpdated: (session: Session) => void;
}) {
  const { markSaving, markSaved } = useSettingsStatus();
  async function createCompactionPolicy(name: string, config: Record<string, unknown>): Promise<boolean> {
    markSaving();
    try {
      await apiFetch("/v1/policy-profiles", { method: "POST", body: JSON.stringify({ name, kind: "compaction", config }) });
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

  async function patchSession(body: Record<string, unknown>) {
    if (!session) return;
    markSaving();
    try {
      const updated = await apiFetch<Session>(`/v1/sessions/${encodeURIComponent(session.id)}`, {
        method: "PATCH", body: JSON.stringify(body),
      });
      onSessionUpdated(updated);
      setError(null);
      markSaved();
    } catch (reason) {
      setError((reason as Error).message);
    }
  }

  const t = useT();

  return <section className="settings-tab-section" aria-labelledby="settings-context-heading">
    <header><h2 id="settings-context-heading">{t("settings.context.title")}</h2>
      <p>{t("settings.context.desc")}</p></header>
    <CompactionPolicyEditor policies={policies} models={models} onCreate={createCompactionPolicy} onDefault={setDefault} />
    <SettingsSection title={t("settings.context.currentSession")} description={session ? session.title : t("settings.context.selectSession")} className="current-session-settings">
      <div className="session-default-grid">
        <label className="session-model-select">{t("settings.context.defaultModel")}<select disabled={!session}
          value={session?.defaultModelProfileId ?? ""}
          onChange={event => void patchSession({ defaultModelProfileId: event.target.value || null })}>
          <option value="">{t("settings.context.useGlobalDefault")}</option>{models.map(model =>
            <option key={model.id} value={model.id}>{model.displayName || model.modelName}</option>)}
        </select></label>
        <label className="session-model-select">{t("settings.context.compaction")}<select disabled={!session}
          value={session?.compactionPolicyProfileId ?? ""}
          onChange={event => void patchSession({ compactionPolicyProfileId: event.target.value || null })}>
          <option value="">{t("settings.context.useGlobalDefault")}</option>{policies.filter(policy => policy.kind === "compaction" && policy.status === "active").map(policy =>
            <option key={policy.id} value={policy.id}>{policy.name} v{policy.version}</option>)}
        </select></label>
      </div>
    </SettingsSection>
    <StandingApprovalsSection sessionId={session?.id ?? null} />
  </section>;
}

function StandingApprovalsSection({ sessionId }: { sessionId: string | null }) {
  const t = useT();
  const { markSaving, markSaved } = useSettingsStatus();
  const [rules, setRules] = useState<StandingApproval[]>([]);
  const [loadedSessionID, setLoadedSessionID] = useState<string | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);

  useEffect(() => {
    if (!sessionId) return;
    let cancelled = false;
    void apiFetch<{ items: StandingApproval[] }>(`/v1/sessions/${encodeURIComponent(sessionId)}/standing-approvals`)
      .then((data) => {
        if (cancelled) return;
        setRules(data?.items ?? []);
        setLoadError(null);
        setLoadedSessionID(sessionId);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        setRules([]);
        setLoadError((err as Error).message);
        setLoadedSessionID(sessionId);
      });
    return () => { cancelled = true; };
  }, [sessionId]);

  const loaded = loadedSessionID === sessionId;
  const visibleRules = loaded ? rules : [];
  const loading = !loaded;
  const error = loaded ? loadError : null;

  const revoke = useCallback(async (ruleId: string) => {
    if (!sessionId) return;
    markSaving();
    try {
      await apiFetch(`/v1/sessions/${encodeURIComponent(sessionId)}/standing-approvals/${encodeURIComponent(ruleId)}/revoke`, { method: "POST" });
      setRules(prev => prev.filter(r => r.id !== ruleId));
      setLoadError(null);
      markSaved();
    } catch (err) {
      setLoadError((err as Error).message);
    }
  }, [sessionId, markSaving, markSaved]);

  if (!sessionId) return null;

  return <SettingsSection title={t("settings.context.approvalsTitle")} description={t("settings.context.approvalsDescription")} className="standing-approvals-section">
    {loading && <div className="settings-empty">{t("settings.common.loading")}</div>}
    {!loading && error && <div className="settings-error">{error}</div>}
    {!loading && !error && visibleRules.length === 0 &&
      <div className="settings-empty">{t("settings.context.approvalsEmpty")}</div>}
    {!loading && visibleRules.length > 0 && <SettingsList>
      {visibleRules.map(rule => <SettingsRow
        key={rule.id}
        title={rule.toolName}
        meta={rule.scopeDisplay}
        actions={<button className="secondary-btn" onClick={() => revoke(rule.id)}>{t("settings.context.revoke")}</button>}
      />)}
    </SettingsList>}
  </SettingsSection>;
}
