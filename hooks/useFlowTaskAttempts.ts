"use client";

import { useEffect, useState } from "react";
import { apiFetch } from "@/lib/worker-api.client";
import { taskAttempts, type FlowTaskAttempt } from "@/lib/flow-attempts";
import type { components } from "@/lib/worker-api.gen";

type ActivityPage = components["schemas"]["DelegationActivityPage"];

/**
 * The attempt history of one flow task, read on demand from the parent Run's
 * delegation children. The substrate is permanent (a dispatch's group and result
 * survive even after a retry clears the node checkpoint), so this is a one-shot
 * fetch when the inspector opens rather than a poll: the run-detail poll already
 * keeps the node's live attempt count fresh.
 */
export function useFlowTaskAttempts(
  runId: string | undefined,
  handle: string | undefined,
  enabled: boolean,
): { attempts: FlowTaskAttempt[]; error: string | null } {
  const [attempts, setAttempts] = useState<FlowTaskAttempt[]>([]);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!enabled || !runId || !handle) return;
    const controller = new AbortController();
    let cancelled = false;
    void (async () => {
      try {
        const page = await apiFetch<ActivityPage>(
          `/v1/runs/${encodeURIComponent(runId)}/children`,
          { signal: controller.signal },
        );
        if (cancelled) return;
        setAttempts(taskAttempts(page?.groups ?? [], runId, handle));
        setError(null);
      } catch (reason) {
        if (!cancelled) setError((reason as Error).message);
      }
    })();
    return () => {
      cancelled = true;
      controller.abort();
    };
  }, [runId, handle, enabled]);

  if (!enabled || !runId || !handle) return { attempts: [], error: null };
  return { attempts, error };
}