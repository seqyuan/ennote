"use client";

import { useCallback, useState } from "react";
import { useT } from "@/components/LocaleProvider";
import { apiFetch } from "@/lib/worker-api.client";

/**
 * Export of a published revision's hero.md. The Worker serves the STORED
 * bytes (not a re-encoding) in a JSON envelope; the client downloads them as
 * `<handle>@<revisionId>.md`. The digest shown before download covers the
 * normalized document — re-verification is Parse -> SourceDigest, never a
 * bare checksum of the file.
 */
export interface HeroExportPayload {
  filename: string;
  digest: string;
  source: string;
}

interface RevisionSummary { version: number }
interface RevisionSource { handle: string; revisionId: string; digest: string; filename: string; source: string }

export async function fetchLatestHeroExport(heroId: string): Promise<HeroExportPayload | null> {
  const encoded = encodeURIComponent(heroId);
  const revisions = await apiFetch<RevisionSummary[]>(`/v1/global-heroes/${encoded}/versions`);
  if (revisions.length === 0) return null;
  const latest = revisions.reduce((max, revision) => revision.version > max.version ? revision : max, revisions[0]);
  const revisionId = `v${String(latest.version).padStart(6, "0")}`;
  const data = await apiFetch<RevisionSource>(`/v1/global-heroes/${encoded}/versions/${revisionId}/source`);
  return { filename: `${data.handle}@${data.revisionId}.md`, digest: data.digest, source: data.source };
}

export function downloadHeroExport(payload: HeroExportPayload) {
  const url = URL.createObjectURL(new Blob([payload.source], { type: "text/markdown" }));
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = payload.filename;
  anchor.click();
  URL.revokeObjectURL(url);
}

export function useHeroExport(onError: (message: string) => void) {
  const t = useT();
  const [payload, setPayload] = useState<HeroExportPayload | null>(null);
  const request = useCallback(async (heroId: string) => {
    try {
      const next = await fetchLatestHeroExport(heroId);
      if (!next) { onError(t("settings.heroes.exportNone")); return; }
      setPayload(next);
    } catch (reason) {
      onError((reason as Error).message);
    }
  }, [onError, t]);
  const confirm = useCallback(() => {
    if (payload) downloadHeroExport(payload);
    setPayload(null);
  }, [payload]);
  const cancel = useCallback(() => setPayload(null), []);
  return { payload, request, confirm, cancel };
}