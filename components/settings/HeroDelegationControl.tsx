"use client";

import { useEffect, useState } from "react";
import { useT } from "@/components/LocaleProvider";
import { apiFetch } from "@/lib/worker-api.client";

/**
 * The delegation kill switch for one published Hero. Operational state, not
 * Hero content: flipping it writes agents/heroes/.control/delegation.json on
 * the Worker and takes effect immediately — no publish, no new revision.
 * Disabling blocks new Host-delegated children (including parents holding an
 * older frozen snapshot); direct @hero invocation is unaffected.
 */
export interface HeroDelegationState {
  heroId: string;
  enabled: boolean;
  epoch: number;
  activeDelegationItems: number;
}

export function HeroDelegationControl({ heroId, onState, onError }: {
  heroId: string;
  onState: (state: HeroDelegationState | null) => void;
  onError: (message: string) => void;
}) {
  const t = useT();
  const [state, setState] = useState<HeroDelegationState | null>(null);
  const [busy, setBusy] = useState(false);

  // The parent keys this component by heroId, so a hero switch remounts it
    // with fresh state instead of resetting state synchronously in the effect.
  useEffect(() => {
    let cancelled = false;
    void apiFetch<HeroDelegationState>(`/v1/global-heroes/${encodeURIComponent(heroId)}/delegation`)
      .then((next) => { if (!cancelled) { setState(next); onState(next); } })
      .catch((reason) => { if (!cancelled) onError((reason as Error).message); });
    return () => { cancelled = true; };
  }, [heroId, onState, onError]);

  const toggle = async () => {
    if (!state || busy) return;
    setBusy(true);
    try {
      const next = await apiFetch<HeroDelegationState>(
        `/v1/global-heroes/${encodeURIComponent(heroId)}/delegation`,
        { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ enabled: !state.enabled }) },
      );
      setState(next);
      onState(next);
    } catch (reason) {
      onError((reason as Error).message);
    } finally {
      setBusy(false);
    }
  };

  if (!state) return null;
  return (
    <div className="global-hero-delegation">
      <label className="global-hero-mode">
        <input type="checkbox" checked={state.enabled} disabled={busy} onChange={() => void toggle()} />
        <span>{t("settings.heroes.delegation.enable")}</span>
      </label>
      <p className="global-hero-hint">{t("settings.heroes.delegation.hint")}</p>
      <p className="global-hero-hint">{t("settings.heroes.delegation.meta", { epoch: state.epoch, active: state.activeDelegationItems })}</p>
    </div>
  );
}