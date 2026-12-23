"use client";

import { useCallback, useEffect, useState, createContext, useContext, type ReactNode } from "react";
import type { components } from "@/lib/worker-api.gen";
import { apiFetch } from "@/lib/worker-api.client";
import type { SettingsTab } from "@/components/settings/types";
import { offerHeroDraft } from "@/components/settings/hero-draft-handoff";
import {
  recentProjectId, readStoredId, SELECTED_PROJECT_KEY, writeStoredId,
} from "@/lib/ensure-blank-session";

type Project = components["schemas"]["Project"];
type ProjectWorkspace = components["schemas"]["ProjectWorkspace"];

const PINNED_KEY = "ennote-pinned-projects";

interface WorkspaceValue {
  projects: Project[];
  /** True after the first /v1/projects fetch settles (success or failure). */
  projectsReady: boolean;
  selectedProject: string | null;
  switchProject: (projectId: string) => void;
  createProjectOpen: boolean;
  openCreateProject: () => void;
  confirmCreateProject: (name: string, hostPath: string) => Promise<void>;
  cancelCreateProject: () => void;
  createProjectBusy: boolean;
  settingsOpen: boolean;
  /** Section the opener asked for (dsh onboarding targets a section);
   *  undefined means the page opens on its first tab. */
  settingsTab: SettingsTab | undefined;
  openSettings: (tab?: SettingsTab) => void;
  closeSettings: () => void;
  /** Monotonic request counter: the shell switches to the Heroes view when it
   *  advances (a temporary Hero was offered as a draft from the conversation). */
  heroesViewRequest: number;
  openHeroDraft: (draft: import("@/components/settings/hero-model").HeroDocument) => void;
  pinnedProjectIds: string[];
  togglePinProject: (projectId: string) => void;
  renameProject: (projectId: string, name: string) => Promise<void>;
  deleteProject: (projectId: string) => Promise<void>;
  workspaceFor: (projectId: string) => ProjectWorkspace | undefined;
}

const WorkspaceContext = createContext<WorkspaceValue | null>(null);

export function useWorkspace(): WorkspaceValue {
  const value = useContext(WorkspaceContext);
  if (!value) throw new Error("useWorkspace must be used inside <WorkspaceProvider>");
  return value;
}

/**
 * WorkspaceProvider owns the cross-page project navigation state shared by the
 * chat shell (/), the Heroes page (/heroes), and the Graphs page (/graphs):
 * project catalog + selection, project creation dialog, settings page
 * visibility, and the pinned-project list (localStorage).
 *
 * Session selection, session trees, and chat state stay in AppShell.
 */
export function WorkspaceProvider({ children }: { children: ReactNode }) {
  const [projects, setProjects] = useState<Project[]>([]);
  const [projectsReady, setProjectsReady] = useState(false);
  const [selectedProject, setSelectedProject] = useState<string | null>(null);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [settingsTab, setSettingsTab] = useState<SettingsTab | undefined>(undefined);
  const [creatingProject, setCreatingProject] = useState(false);
  const [creatingProjectBusy, setCreatingProjectBusy] = useState(false);
  const [workspaceMap, setWorkspaceMap] = useState<Map<string, ProjectWorkspace>>(new Map());
  const [pinnedProjectIds, setPinnedProjectIds] = useState<string[]>(() => {
    try {
      const raw = localStorage.getItem(PINNED_KEY);
      const parsed: unknown = raw ? JSON.parse(raw) : [];
      return Array.isArray(parsed) ? parsed.filter((item): item is string => typeof item === "string") : [];
    } catch {
      return [];
    }
  });

  useEffect(() => {
    apiFetch<Project[]>("/v1/projects").then((list) => {
      setProjects(list);
      setSelectedProject((current) => {
        const next = current && list.some((project) => project.id === current)
          ? current
          : (() => {
            const stored = readStoredId(SELECTED_PROJECT_KEY);
            if (stored && list.some((project) => project.id === stored)) return stored;
            return recentProjectId(list) ?? null;
          })();
        writeStoredId(SELECTED_PROJECT_KEY, next);
        return next;
      });
    }).catch(() => {}).finally(() => setProjectsReady(true));
  }, []);

  const switchProject = useCallback((projectId: string) => {
    setSettingsOpen(false);
    setSelectedProject(projectId);
    writeStoredId(SELECTED_PROJECT_KEY, projectId);
  }, []);

  const openSettings = useCallback((tab?: SettingsTab) => {
    setSettingsTab(tab);
    setSettingsOpen(true);
  }, []);
  const closeSettings = useCallback(() => {
    setSettingsOpen(false);
    setSettingsTab(undefined);
  }, []);
  const [heroesViewRequest, setHeroesViewRequest] = useState(0);
  const openHeroDraft = useCallback((draft: import("@/components/settings/hero-model").HeroDocument) => {
    offerHeroDraft(draft);
    setHeroesViewRequest((n) => n + 1);
  }, []);

  const openCreateProject = useCallback(() => {
    setCreatingProjectBusy(false);
    setCreatingProject(true);
  }, []);

  const confirmCreateProject = useCallback(async (name: string, hostPath: string) => {
    setCreatingProjectBusy(true);
    try {
      const result = await apiFetch<{ project: Project; workspace: ProjectWorkspace }>("/v1/projects", {
        method: "POST", body: JSON.stringify({ name, hostPath }),
      });
      setCreatingProject(false);
      if (result.workspace) {
        setWorkspaceMap((previous) => new Map(previous).set(result.project.id, result.workspace));
      }
      setProjects(await apiFetch<Project[]>("/v1/projects"));
      switchProject(result.project.id);
    } finally {
      setCreatingProjectBusy(false);
    }
  }, [switchProject]);

  const cancelCreateProject = useCallback(() => {
    if (creatingProjectBusy) return;
    setCreatingProject(false);
  }, [creatingProjectBusy]);

  const togglePinProject = useCallback((projectId: string) => {
    setPinnedProjectIds((current) => {
      const next = current.includes(projectId)
        ? current.filter((id) => id !== projectId)
        : [...current, projectId];
      try {
        localStorage.setItem(PINNED_KEY, JSON.stringify(next));
      } catch {
        /* localStorage unavailable: keep in-memory only */
      }
      return next;
    });
  }, []);

  const renameProject = useCallback(async (projectId: string, name: string) => {
    const updated = await apiFetch<Project>(`/v1/projects/${encodeURIComponent(projectId)}`, {
      method: "PATCH", body: JSON.stringify({ name }),
    });
    setProjects((current) => current.map((project) => project.id === projectId ? updated : project));
  }, []);

  const deleteProject = useCallback(async (projectId: string) => {
    await apiFetch<Project>(`/v1/projects/${encodeURIComponent(projectId)}`, { method: "DELETE" });
    setProjects((current) => current.filter((project) => project.id !== projectId));
    setWorkspaceMap((previous) => {
      const next = new Map(previous);
      next.delete(projectId);
      return next;
    });
    setPinnedProjectIds((current) => current.filter((id) => id !== projectId));
    setSelectedProject((current) => {
      if (current !== projectId) return current;
      writeStoredId(SELECTED_PROJECT_KEY, null);
      return null;
    });
  }, []);

  const workspaceFor = useCallback((projectId: string) => workspaceMap.get(projectId), [workspaceMap]);

  const value: WorkspaceValue = {
    projects, projectsReady, selectedProject, switchProject,
    createProjectOpen: creatingProject, openCreateProject, confirmCreateProject, cancelCreateProject,
    createProjectBusy: creatingProjectBusy,
    settingsOpen, settingsTab, openSettings, closeSettings, heroesViewRequest, openHeroDraft,
    pinnedProjectIds, togglePinProject, renameProject, deleteProject, workspaceFor,
  };
  return <WorkspaceContext.Provider value={value}>{children}</WorkspaceContext.Provider>;
}

// Re-export for consumers that only need the loading hook.
export const pinnedProjectsStorageKey = PINNED_KEY;
