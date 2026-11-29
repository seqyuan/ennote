"use client";

import { useCallback, useState } from "react";
import { apiFetch } from "@/lib/worker-api.client";
import { useLocale } from "@/components/LocaleProvider";
import { translate } from "@/lib/messages";
import type { SkillSearchResult } from "@/components/settings/types";

export function useSkillMarketplace(
  projectId: string | null,
  projectTrusted: boolean,
  reload: () => Promise<void>,
  setError: (value: string | null) => void,
): {
  query: string;
  setQuery: (value: string) => void;
  results: SkillSearchResult[];
  searching: boolean;
  searched: boolean;
  installScope: "global" | "project";
  setInstallScope: (scope: "global" | "project") => void;
  installing: string | null;
  search: () => Promise<void>;
  install: (pkg: string) => Promise<void>;
} {
  // The hook builds user-visible fallbacks and confirm copy, so it translates
  // them itself; a board translated only at the JSX layer would answer in
  // English the moment an operation failed.
  const { locale } = useLocale();
  const t = useCallback(
    (key: string, params?: Record<string, string | number>) => translate(locale, key, params),
    [locale],
  );
  const [query, setQuery] = useState("");
  const [results, setResults] = useState<SkillSearchResult[]>([]);
  const [searching, setSearching] = useState(false);
  const [searched, setSearched] = useState(false);
  const [installScope, setInstallScope] = useState<"global" | "project">("global");
  const [installing, setInstalling] = useState<string | null>(null);

  const search = useCallback(async () => {
    const q = query.trim();
    if (!q) return;
    setSearching(true);
    try {
      const data = await apiFetch<{ results: SkillSearchResult[] }>(
        `/v1/skills/search?q=${encodeURIComponent(q)}&limit=20`,
      );
      setResults(data.results ?? []);
      setSearched(true);
      setError(null);
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : t("settings.skills.error.search"));
    } finally {
      setSearching(false);
    }
  }, [query, setError, t]);

  const install = useCallback(async (pkg: string) => {
    if (installScope === "project" && !projectTrusted) {
      setError(t("settings.skills.error.untrusted"));
      return;
    }
    setInstalling(pkg);
    try {
      await apiFetch<{ success: boolean; output?: string }>("/v1/skills/install", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          package: pkg, scope: installScope,
          ...(installScope === "project" && projectId ? { projectId } : {}),
        }),
      });
      setError(null);
      setResults((current) => current.filter((item) => item.package !== pkg));
      await reload();
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : t("settings.skills.error.install"));
    } finally {
      setInstalling(null);
    }
  }, [installScope, projectTrusted, projectId, setError, reload, t]);

  return {
    query, setQuery,
    results, searching, searched,
    installScope, setInstallScope,
    installing,
    search, install,
  };
}
