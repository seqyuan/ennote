"use client";

import { useEffect, useState } from "react";
import { apiFetch } from "@/lib/worker-api.client";
import { runArtifactRefs } from "@/lib/flow-attempts";
import type { ArtifactReference } from "@/lib/artifacts";
import type { components } from "@/lib/worker-api.gen";

type ActivityPage = components["schemas"]["DelegationActivityPage"];

/**
 * The artifacts a flow Run produced, read on demand from the meta-Run's
 * delegation children when its card expands. One-shot like the attempt history:
 * the substrate is permanent, and the run-detail poll keeps node state fresh, so
 * this fetches once per expansion rather than polling.
 */
export function useFlowRunArtifacts(
  runId: string | undefined,
  enabled: boolean,
): { artifacts: ArtifactReference[]; error: string | null } {
  const [artifacts, setArtifacts] = useState<ArtifactReference[]>([]);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!enabled || !runId) return;
    const controller = new AbortController();
    let cancelled = false;
    void (async () => {
      try {
        const page = await apiFetch<ActivityPage>(
          `/v1/runs/${encodeURIComponent(runId)}/children`,
          { signal: controller.signal },
        );
        if (cancelled) return;
        setArtifacts(runArtifactRefs(page?.groups ?? [], runId));
        setError(null);
      } catch (reason) {
        if (!cancelled) setError((reason as Error).message);
      }
    })();
    return () => {
      cancelled = true;
      controller.abort();
    };
  }, [runId, enabled]);

  if (!enabled || !runId) return { artifacts: [], error: null };
  return { artifacts, error };
}