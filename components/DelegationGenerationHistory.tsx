"use client";

import { useT } from "@/components/LocaleProvider";

import { History } from "lucide-react";
import type { components } from "@/lib/worker-api.gen";

type DelegationInspection = components["schemas"]["DelegationInspection"];

function formatTime(value: string | undefined): string {
  if (!value) return "";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
}

// DelegationGenerationHistory is a compact disclosure over the explicit
// generation history of one delegation group: generation number, kind, status,
// selection/reuse counts, and timestamps. It is read-only and derived from the
// inspection projection.
export function DelegationGenerationHistory({ inspection }: { inspection: DelegationInspection }) {
  const t = useT();
  const generations = inspection.generations ?? [];
  if (generations.length === 0) return null;
  const current = inspection.currentGeneration ?? 0;
  return <details className="generation-history">
    <summary>
      <History size={12} aria-hidden="true" />
      <span>{t("delegation.generations", { count: String(generations.length) })}</span>
    </summary>
    <div className="generation-history-body">
      {generations.map(generation => (
        <div className="generation-row" key={generation.id} data-generation={generation.generation}>
          <strong>
            {generation.generation === current
              ? t("delegation.generationCurrent", { n: String(generation.generation) })
              : t("delegation.generation", { n: String(generation.generation) })}
          </strong>
          <span>
            {generation.kind}
            {" · "}
            {t("delegation.selectedCount", { count: String(generation.retrySelection?.length ?? 0) })}
            {" · "}
            {t("delegation.reusedCount", { count: String(generation.reusedAttempts?.length ?? 0) })}
          </span>
          <span className="generation-status-tag" data-status={generation.status}>{generation.status}</span>
          <details className="generation-detail">
            <summary>{t("delegation.details")}</summary>
            <ul>
              <li>{t("delegation.created")} <time>{formatTime(generation.createdAt)}</time></li>
              {generation.completedAt && <li>{t("delegation.completed")} <time>{formatTime(generation.completedAt)}</time></li>}
              {generation.retrySelection?.length > 0 && (
                <li>{t("delegation.retriedItems", { items: generation.retrySelection.join(", ") })}</li>
              )}
              {generation.reusedAttempts?.map(reference => (
                <li key={reference.attemptId}>
                  {t("delegation.reusedAttempt", { item: reference.itemId, generation: String(reference.generation) })}
                  {reference.resultDigest ? ` · ${reference.resultDigest.slice(0, 12)}…` : ""}
                </li>
              ))}
            </ul>
          </details>
        </div>
      ))}
    </div>
  </details>;
}
