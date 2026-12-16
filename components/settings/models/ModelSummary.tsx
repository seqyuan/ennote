"use client";

import { Brain, Eye, Wrench } from "lucide-react";
import { useT } from "@/components/LocaleProvider";
import { formatCapacity } from "@/lib/capacity";
import type { ModelProfile } from "@/components/settings/types";

// Display-only window bar. The width maps the stored contextWindow onto a log2
// scale (1K..1M) so an 8K model and a 1M model are both legible and comparable.
// This visualizes a value that remains freely editable in the editor — it is NOT
// a selector and imposes no fixed steps. (Qoder's 200K/400K/1M slider ticks are
// its catalog constants; copying them as selectable steps would narrow the
// editable range, a regression we deliberately avoid.)
const WINDOW_MIN = 1024;
const WINDOW_MAX = 1_048_576;
function windowWidth(tokens: number): number {
  const clamped = Math.min(Math.max(tokens, WINDOW_MIN), WINDOW_MAX);
  const fraction = Math.log2(clamped / WINDOW_MIN) / Math.log2(WINDOW_MAX / WINDOW_MIN);
  return Math.round(fraction * 100);
}

/** Read-only per-model rows shown under a provider when its editor is closed:
 *  name, default marker, a context-window bar, and capability badges. Editing
 *  still happens through the provider's Edit flow; this only makes the model
 *  set (and its capabilities) visible at a glance. */
export function ModelSummary({ models }: { models: readonly ModelProfile[] }) {
  const t = useT();
  if (models.length === 0) {
    return <p className="settings-models-inherited">{t("settings.models.modelsInherited")}</p>;
  }
  return (
    <ul className="settings-models-summary">
      {models.map(model => (
        <li key={model.id} className="settings-models-summary-row">
          <span className="settings-models-summary-name">
            <span className="settings-models-summary-label">{model.displayName || model.modelName}</span>
            {model.isDefault && <span className="settings-models-default-tag">{t("settings.models.defaultTag")}</span>}
          </span>
          <span className="settings-models-window" aria-label={`${t("settings.models.contextWindow")}: ${formatCapacity(model.contextWindow)}`}>
            <span className="settings-models-window-track" aria-hidden="true">
              <span className="settings-models-window-fill" style={{ width: `${String(windowWidth(model.contextWindow))}%` }} />
            </span>
            <span className="settings-models-window-label">{formatCapacity(model.contextWindow)}</span>
          </span>
          <span className="settings-models-caps">
            {model.supportsThinking && (
              <span className="settings-models-cap" role="img" aria-label={t("settings.models.capThinking")} title={t("settings.models.capThinking")}>
                <Brain size={13} aria-hidden="true" />
              </span>
            )}
            {model.supportsVision && (
              <span className="settings-models-cap" role="img" aria-label={t("settings.models.capVision")} title={t("settings.models.capVision")}>
                <Eye size={13} aria-hidden="true" />
              </span>
            )}
            {model.supportsToolUse && (
              <span className="settings-models-cap" role="img" aria-label={t("settings.models.capToolUse")} title={t("settings.models.capToolUse")}>
                <Wrench size={13} aria-hidden="true" />
              </span>
            )}
          </span>
        </li>
      ))}
    </ul>
  );
}
