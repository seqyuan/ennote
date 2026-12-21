"use client";

import { useEffect, useRef, useState } from "react";
import { useT } from "@/components/LocaleProvider";
import { apiFetch } from "@/lib/worker-api.client";
import type { components } from "@/lib/worker-api.gen";

type Verdict = components["schemas"]["FlowValidationResult"];

// The verdict is a courtesy report, so a check is debounced rather than run on
// every keystroke; the digest is the trigger because it changes when the draft
// settles, not on each transient edit.
const checkDelayMs = 500;

/**
 * The publish verdict for the current draft, shown in the editor header before
 * the reader commits to a revision. It runs the same validator POST publish runs
 * (GET publish-check) and reports; it never gates the Publish button itself.
 */
export function GraphPublishCheck({ graphId, digest }: { graphId: string; digest: string | null }) {
  const t = useT();
  const [verdict, setVerdict] = useState<Verdict | null>(null);
  const [state, setState] = useState<"checking" | "ready" | "unavailable">("checking");
  const requestId = useRef(0);

  useEffect(() => {
    const id = ++requestId.current;
    const timer = window.setTimeout(() => {
      setState("checking");
      void apiFetch<Verdict>(`/v1/graphs/${encodeURIComponent(graphId)}/publish-check`)
        .then((result) => { if (requestId.current === id) { setVerdict(result); setState("ready"); } })
        .catch(() => { if (requestId.current === id) { setVerdict(null); setState("unavailable"); } });
    }, checkDelayMs);
    return () => window.clearTimeout(timer);
  }, [graphId, digest]);

  if (state === "checking") {
    return <span className="graph-publish-check is-checking" role="status">{t("graph.publishCheck.checking")}</span>;
  }
  if (state === "unavailable") {
    return <span className="graph-publish-check is-unavailable" role="status">{t("graph.publishCheck.unavailable")}</span>;
  }
  const warnings = verdict?.warnings ?? [];
  if (verdict?.valid) {
    return (
      <div className="graph-publish-check is-ready" role="status">
        <span>{t("graph.publishCheck.ready")}</span>
        {warnings.length > 0 && (
          <ul className="graph-publish-warnings">
            {warnings.map((item, index) => (
              <li key={`${item.code}.${item.field}.${index}`}>
                {t("graph.publishCheck.warning", { code: item.code ?? "", message: item.message ?? "" })}
              </li>
            ))}
          </ul>
        )}
      </div>
    );
  }
  const diagnostics = verdict?.diagnostics ?? [];
  return (
    <div className="graph-publish-check is-blocked" role="status">
      <strong>{t("graph.publishCheck.blocked")}</strong>
      <ul>{diagnostics.map((item, index) => (
        <li key={`${item.code}.${item.field}.${index}`}>{t("graph.publishCheck.diagnostic", { code: item.code ?? "", message: item.message ?? "" })}</li>
      ))}</ul>
      {warnings.length > 0 && (
        <ul className="graph-publish-warnings">
          {warnings.map((item, index) => (
            <li key={`${item.code}.${item.field}.${index}`}>
              {t("graph.publishCheck.warning", { code: item.code ?? "", message: item.message ?? "" })}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}