"use client";

import { useState, useCallback, useRef, useEffect } from "react";
import { SessionSidebar } from "./SessionSidebar";
import { ChatWindow } from "./ChatWindow";
import { TopBar } from "./TopBar";
import { RightPanel } from "./RightPanel";
import { RightPanelResizeHandle } from "./RightPanelResizeHandle";
import { FilePreviewWindow } from "./FilePreviewWindow";
import { ResizeHandle } from "./ResizeHandle";
import { AppShellDialogs } from "./AppShellDialogs";
import { SettingsPage } from "./settings/SettingsPage";
import { OfflineBanner } from "./OfflineBanner";
import { useResizable } from "@/hooks/useResizable";
import { useRightPanelWidth } from "@/hooks/useRightPanelWidth";
import { useOverlayLayer } from "@/hooks/useOverlayLayer";
import { useSessionTitle } from "@/hooks/useSessionTitle";
import { useProjectSessions } from "@/hooks/useProjectSessions";
import { useSidebarProjectGroups } from "@/hooks/useSidebarProjectGroups";
import { ChildProgressProvider } from "@/hooks/useChildProgress";
import { useWorkspace } from "./WorkspaceProvider";
import { onHeroDraftOffered } from "./settings/hero-draft-handoff";
import { useOnboardingSettings } from "@/hooks/useOnboardingSettings";
import { useRunningSessionIds } from "@/hooks/useRunningSessionIds";
import { useSettingsProfiles } from "@/hooks/useSettingsProfiles";
import { usePromptTemplates } from "@/hooks/usePromptTemplates";
import { useChatController } from "@/hooks/useChatController";
import { useMiniStatusProps } from "@/hooks/useMiniStatus";
import { useMediaQuery } from "@/hooks/useMediaQuery";
import { useProjectFiles } from "@/hooks/useProjectFiles";
import { useProjectSelector } from "@/hooks/useProjectSelector";
import { useCanvasArtifactIntent } from "@/hooks/useCanvasArtifactIntent";
import { SettingsView } from "./SettingsView";
import type { WorkspaceView } from "./workspace-view";
import { useWorkspaceSessionConnect } from "@/hooks/useWorkspaceSessionConnect";
import { useWorkerReachability } from "@/hooks/useWorkerReachability";
import { reuseOrCreateBlankSession, SELECTED_SESSION_KEY, writeStoredId } from "@/lib/ensure-blank-session";
import { apiFetch } from "@/lib/worker-api.client";
import { useT } from "@/components/LocaleProvider";
import type { SettingsTab, Session } from "@/components/settings/types";

export function AppShell({ initialView = "chat" }: { initialView?: WorkspaceView }) {
  const t = useT();
  const isMobile = useMediaQuery("(max-width: 640px)");
  const {
    projects, projectsReady, selectedProject, switchProject: workspaceSwitchProject,
    openCreateProject,
    settingsOpen, settingsTab, openSettings: workspaceOpenSettings, closeSettings: workspaceCloseSettings,
    workspaceFor, togglePinProject, pinnedProjectIds, renameProject, deleteProject,
  } = useWorkspace();

  // selectedSessionRef mirrors the latest pick for in-flight blank auto-connect.
  const [selectedSession, setSelectedSessionState] = useState<string | null>(null);
  const selectedSessionRef = useRef<string | null>(null);

  // Main-area view (chat / heroes / graphs): switching swaps only the
  // center+right region; the URL stays in sync (?view=heroes) so deep links and
  // back/forward preserve the view.
  const [view, setView] = useState<WorkspaceView>(initialView ?? "chat");
  const changeView = useCallback((next: WorkspaceView) => {
    setView(next);
    if (typeof window !== "undefined") {
      window.history.replaceState(null, "", next === "chat" ? "/" : `/?view=${next}`);
    }
  }, []);

  // A temporary Hero offered from the conversation opens the Heroes editor.
  // Subscription, not a counter effect: the view switch happens in the offer
  // callback, never synchronously in an effect body.
  useEffect(() => onHeroDraftOffered(() => changeView("heroes")), [changeView]);
  useEffect(() => {
    const applyFromUrl = () => {
      if (typeof window === "undefined") return;
      const candidate = new URLSearchParams(window.location.search).get("view");
      if (candidate === "heroes" || candidate === "graphs" || candidate === "chat") {
        setView(candidate);
      }
    };
    applyFromUrl();
    window.addEventListener("popstate", applyFromUrl);
    return () => window.removeEventListener("popstate", applyFromUrl);
  }, []);

  const selectSession = useCallback((sessionId: string | null) => {
    selectedSessionRef.current = sessionId;
    setSelectedSessionState(sessionId);
    writeStoredId(SELECTED_SESSION_KEY, sessionId);
  }, []);

  // Resizable panels
  const sidebarResize = useResizable({
    initialWidth: 280, minWidth: 264, maxWidth: 420,
    storageKey: "--ennote-sidebar-width", cssVariable: "--ennote-sidebar-width",
  });

  // Project selector dropdown for the sidebar; ChatWindow owns the middle one.
  const projectSelector = useProjectSelector();

  // Right panel layout state (file tabs live in useFileTabs)
  const [sidebarOpen, setSidebarOpen] = useState(true);

  // The panel shares its row with the conversation, so its width comes from the
  // room left over rather than from the stored number alone.
  const rightPanelResize = useRightPanelWidth(sidebarOpen && !isMobile ? sidebarResize.width : 0);
  const [previewFile, setPreviewFile] = useState<{ projectId: string; path: string; name: string } | null>(null);

  // Top bar
  const navigationTriggerRef = useRef<HTMLButtonElement>(null);
  // Settings view's mobile menu button (no chat TopBar on Heroes/Graphs views).
  const settingsMenuTriggerRef = useRef<HTMLButtonElement>(null);

  const closeMobileNavigation = useCallback(() => {
    setSidebarOpen(false);
    window.requestAnimationFrame(() => {
      (navigationTriggerRef.current ?? settingsMenuTriggerRef.current)?.focus();
    });
  }, []);

  useEffect(() => {
    if (!isMobile) return;
    const frame = window.requestAnimationFrame(() => setSidebarOpen(false));
    return () => window.cancelAnimationFrame(frame);
  }, [isMobile]);

  useOverlayLayer(isMobile && sidebarOpen, closeMobileNavigation);

  useEffect(() => {
    if (!isMobile || !sidebarOpen) return;
    const navigation = document.querySelector<HTMLElement>(".sidebar-container");
    if (!navigation) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Tab") return;
      const focusable = Array.from(navigation.querySelectorAll<HTMLElement>(
        'button:not(:disabled), input:not(:disabled), select:not(:disabled), [href], [tabindex]:not([tabindex="-1"])',
      )).filter((element) => element.getClientRects().length > 0);
      if (!focusable.length) return;
      const first = focusable[0];
      const last = focusable[focusable.length - 1];
      if (event.shiftKey && document.activeElement === first) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && document.activeElement === last) {
        event.preventDefault();
        first.focus();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [closeMobileNavigation, isMobile, sidebarOpen]);

  const sessionNavigation = useProjectSessions(selectedProject);
  const sidebarGroups = useSidebarProjectGroups(projects, pinnedProjectIds, selectedProject);
  const settings = useSettingsProfiles();
  const replaceSession = sessionNavigation.replaceSession;
  const selectedSessionRecord = sessionNavigation.activeSessions.find(s => s.id === selectedSession);
  const promptCatalog = usePromptTemplates(selectedProject);
  const chat = useChatController({
    selectedSession, sessionRecord: selectedSessionRecord, selectedProject, promptCatalog, settings, replaceSession,
  });

  const runningSessionIds = useRunningSessionIds(
    sidebarGroups.groups.flatMap((group) => [group.projectId]),
    chat.run.activeRun ? selectedSession : null,
  );

  const refreshSettings = settings.refresh;
  const openSettings = useCallback((tab?: SettingsTab) => {
    workspaceOpenSettings(tab);
    void refreshSettings();
  }, [refreshSettings, workspaceOpenSettings]);

  // First-run guidance: open Models once with no usable provider; closing the
  // page persists the dismissal, so a refresh never re-opens it.
  const { closeSettings } = useOnboardingSettings({
    loading: settings.loading,
    error: settings.error,
    providers: settings.providers,
    openSettings,
    closeSettings: workspaceCloseSettings,
  });

  const switchProject = useCallback((projectId: string) => {
    workspaceSwitchProject(projectId);
    changeView("chat");
    selectSession(null);
    sessionNavigation.setView("active");
    sessionNavigation.setQuery("");
    if (isMobile) closeMobileNavigation();
  }, [changeView, closeMobileNavigation, isMobile, selectSession, sessionNavigation, workspaceSwitchProject]);

  // Startup auto-connect (useWorkspaceSessionConnect): the project is already
  // selected by WorkspaceProvider, so reuse/create the blank (switching closes
  // an open Settings page).
  const connectBlankSession = useCallback(async (projectId: string) => {
    // Reuse-or-create can await a create round-trip; a user (or e2e) picking a
    // sidebar session meanwhile must win, so apply the blank only while the
    // selection is unchanged. "New session" navigates nothing, so it still wins.
    const startedWith = selectedSessionRef.current;
    try {
      const session = await reuseOrCreateBlankSession(projectId, sessionNavigation.activeSessions);
      chat.run.setError(null);
      sessionNavigation.replaceSession(session);
      if (selectedSessionRef.current === startedWith) {
        selectSession(session.id);
        changeView("chat");
      }
      await sessionNavigation.refresh();
      sidebarGroups.refresh(projectId);
    } catch (reason) {
      chat.run.setError((reason as Error).message);
    }
  }, [changeView, selectSession, sessionNavigation, sidebarGroups, chat.run]);

  // Sidebar "New session": also switch to the target project first.
  const createSessionIn = useCallback(async (projectId: string) => {
    workspaceSwitchProject(projectId);
    await connectBlankSession(projectId);
  }, [connectBlankSession, workspaceSwitchProject]);

  const createSession = useCallback(async () => {
    if (selectedProject) await createSessionIn(selectedProject);
  }, [createSessionIn, selectedProject]);

  useWorkspaceSessionConnect({
    projectsReady, selectedProject, selectedSession,
    sessions: sessionNavigation.activeSessions, sessionsLoading: sessionNavigation.loading,
    selectSession, connectBlank: connectBlankSession,
  });

  const renameSession = useCallback(async (session: Session, title: string) => {
    const updated = await apiFetch<Session>(`/v1/sessions/${encodeURIComponent(session.id)}`, {
      method: "PATCH", body: JSON.stringify({ title }),
    });
    sessionNavigation.replaceSession(updated);
    sidebarGroups.refresh(session.projectId);
  }, [sessionNavigation, sidebarGroups]);

  const handleRenameProject = useCallback(async (projectId: string, name: string) => {
    await renameProject(projectId, name);
    sidebarGroups.refresh(projectId);
  }, [renameProject, sidebarGroups]);

  const handleDeleteProject = useCallback(async (projectId: string) => {
    await deleteProject(projectId);
  }, [deleteProject]);

  const switchSession = useCallback((sessionId: string) => {
    closeSettings();
    changeView("chat");
    selectSession(sessionId);
    apiFetch<Session>(`/v1/sessions/${encodeURIComponent(sessionId)}`).then(sessionNavigation.replaceSession).catch(() => {});
    if (isMobile) closeMobileNavigation();
  }, [changeView, closeMobileNavigation, closeSettings, isMobile, selectSession, sessionNavigation]);

  const archiveSession = useCallback(async (session: Session) => {
    const succeeded = await sessionNavigation.archive(session);
    if (succeeded) {
      sidebarGroups.refresh(session.projectId);
      sidebarGroups.refreshArchived(session.projectId);
    }
    if (succeeded && selectedSession === session.id) selectSession(null);
  }, [selectSession, sessionNavigation, sidebarGroups, selectedSession]);

  const restoreSession = useCallback(async (session: Session) => {
    await sessionNavigation.restore(session);
    sidebarGroups.refresh(session.projectId);
    sidebarGroups.refreshArchived(session.projectId);
  }, [sessionNavigation, sidebarGroups]);

  // File operations use project-scoped /workspace paths. Host paths are display-only.
  const currentProjectId = selectedSessionRecord?.projectId ?? selectedProject;
  const {
    currentCwd,
    panel,
    handleOpenFile,
    handleOpenFileToSide,
    handlePreviewFile,
    panelOpen,
    openPanel,
    closePanel,
  } = useProjectFiles({
    projectId: currentProjectId,
    workspaceFor,
    setRunError: chat.run.setError,
    onPreviewFile: setPreviewFile,
  });

  useCanvasArtifactIntent(selectedSession, panel);

  const miniStatusProps = useMiniStatusProps(chat.composer, chat.run.status, panel, openPanel, selectedProject ?? currentProjectId ?? undefined);

  // Title editing
  const titleEdit = useSessionTitle({ session: selectedSessionRecord, replaceSession: sessionNavigation.replaceSession });

  const topBarProjectName = currentCwd
    ? currentCwd.replace(/\/+$/, "").split(/[\\/]/).filter(Boolean).pop() || currentCwd
    : "";

  // Sidebar content
  const sidebar = (
    <SessionSidebar
      projects={projects}
      groups={sidebarGroups.groups}
      selectedProject={selectedProject}
      selectedSession={selectedSession}
      settingsOpen={settingsOpen}
      query={sessionNavigation.query}
      setQuery={sessionNavigation.setQuery}
      mutatingId={sessionNavigation.mutatingId}
      announcement={sessionNavigation.announcement}
      pinnedProjectIds={pinnedProjectIds}
      togglePinProject={togglePinProject}
      renameProject={handleRenameProject}
      deleteProject={handleDeleteProject}
      collapsed={sidebarGroups.collapsed}
      toggleCollapsed={sidebarGroups.toggleCollapsed}
      archived={sidebarGroups.archived}
      openArchived={sidebarGroups.openArchived}
      createProject={openCreateProject}
      createSession={createSession}
      createSessionIn={createSessionIn}
      renameSession={renameSession}
      switchProject={switchProject}
      switchSession={switchSession}
      archiveSession={session => void archiveSession(session)}
      restoreSession={session => void restoreSession(session)}
      openSettings={openSettings}
      closeNavigation={closeMobileNavigation}
      runningSessionIds={runningSessionIds}
      onToggleSidebar={() => setSidebarOpen((v) => !v)}
      projectSelector={projectSelector}
      view={view}
      setView={changeView}
    />
  );

  const combinedError = chat.error ?? sessionNavigation.error;
  const clearCombinedError = () => { chat.clearError(); sessionNavigation.setError(null); };
  // Offline App state is read-only (AGENTS.md): the banner explains why a
  // mutation is refused instead of being queued. The signal is Worker
  // reachability, so a machine with no network but a live loopback Worker keeps
  // its write path.
  const workerUnreachable = useWorkerReachability();

  return (
    <ChildProgressProvider>
    <>
      <div className="app-shell" data-testid="ennote-shell" inert={settingsOpen}>
        {/* Mobile overlay backdrop */}
        <div
          className="sidebar-overlay-backdrop"
          data-open={sidebarOpen || undefined}
          onClick={closeMobileNavigation}
        />

        {/* Left sidebar */}
        <div
          className={`sidebar-container${sidebarOpen ? " sidebar-open" : " sidebar-closed"}`}
          role={isMobile && sidebarOpen ? "dialog" : undefined}
          aria-modal={isMobile && sidebarOpen ? "true" : undefined}
          aria-label={isMobile && sidebarOpen ? "Navigation" : undefined}
          id="workspace-navigation"
          style={{
            width: isMobile ? undefined : sidebarOpen ? sidebarResize.width : 0,
            minWidth: isMobile ? undefined : sidebarOpen ? sidebarResize.width : 0,
            transition: sidebarOpen || sidebarResize.isResizing ? "none" : undefined,
          }}
        >
          {sidebar}
        </div>

        {sidebarOpen && !isMobile && (
          <ResizeHandle
            side="right"
            ariaLabel={t("resize.sidebar")}
            value={sidebarResize.width}
            min={264}
            max={420}
            onResizeStart={sidebarResize.beginResize}
            onResize={sidebarResize.resizeBy}
            onResizeEnd={sidebarResize.endResize}
          />
        )}

        {/* Center: chat (or Heroes/Graphs settings view) */}
        <div className="workspace-content" inert={isMobile && sidebarOpen}>
          <OfflineBanner workerUnreachable={workerUnreachable} />
          {view === "chat" ? (
            <>
              {/* Top bar */}
              <TopBar
                sidebarOpen={sidebarOpen}
                onToggleSidebar={() => setSidebarOpen((v) => !v)}
                navigationTriggerRef={navigationTriggerRef}
                session={selectedSessionRecord}
                title={titleEdit}
                projectName={topBarProjectName}
                projectPath={currentCwd}
                branch={{
                  branches: chat.branches.branches,
                  activeBranchId: chat.branches.activeBranchId,
                  loading: chat.branches.loading,
                  changing: chat.branches.changing,
                  disabled: Boolean(chat.run.activeRun),
                  onActivate: chat.branches.activateBranch,
                }}
                rightPanelOpen={panelOpen}
                onToggleRightPanel={() => (panelOpen ? closePanel() : openPanel())}
                attention={{
                  projectId: selectedProject ?? currentProjectId ?? undefined,
                  onNavigate: (item) => {
                    if (item.sessionId && item.sessionId !== selectedSession) switchSession(item.sessionId);
                  },
                }}
                miniStatus={miniStatusProps}
              />

              {/* Chat area */}
              <ChatWindow
                history={chat.history}
                run={chat.run}
                branches={chat.branches}
                composer={chat.composer}
                actions={chat.actions}
                error={combinedError}
                clearError={clearCombinedError}
                projects={projects}
                selectedProject={selectedProject}
                hasModel={settings.models.length > 0}
                pinnedProjectIds={pinnedProjectIds}
                togglePinProject={togglePinProject}
                onSwitchProject={(projectId) => void createSessionIn(projectId)}
                onNewProject={openCreateProject}
                onOpenSettings={openSettings}
              />
            </>
          ) : (
            <SettingsView
              view={view}
              models={settings.models}
              onBackToChat={() => changeView("chat")}
              onOpenMobileNav={() => setSidebarOpen(true)}
              menuTriggerRef={settingsMenuTriggerRef}
            />
          )}
        </div>

        {/* Right panel resize handle (chat view only) */}
        {view === "chat" && panelOpen && <RightPanelResizeHandle resize={rightPanelResize} />}

        {/* Right panel (chat view only) */}
        {view === "chat" && (
          <RightPanel
            open={panelOpen}
            onClose={closePanel}
            resize={rightPanelResize}
            panel={panel}
            projectId={currentProjectId ?? null}
            displayPath={currentCwd}
            onOpenFile={handleOpenFile}
            onOpenFileToSide={handleOpenFileToSide}
            onPreviewFile={handlePreviewFile}
            selectedSession={selectedSession}
            sessionTitle={selectedSessionRecord?.title || selectedSession || ""}
            activeRun={chat.run.activeRun}
            inspectorRunId={chat.run.inspectorRunId}
            status={chat.run.status}
            permissionMode={chat.composer.displayedPermissionMode}
          />
        )}

      </div>

      {previewFile && (
        <FilePreviewWindow
          projectId={previewFile.projectId}
          filePath={previewFile.path}
          fileName={previewFile.name}
          onClose={() => setPreviewFile(null)}
          inert={settingsOpen}
        />
      )}

      {/* Confirm / new-project dialogs, in their original overlay order. */}
      <AppShellDialogs />

      {/* Flat settings page: a full-viewport sibling of the (inert) shell, so
          the chat tree keeps its streaming state and scroll position. */}
      {settingsOpen && (
        <SettingsPage
          onClose={closeSettings}
          initialTab={settingsTab}
          providers={settings.providers}
          models={settings.models}
          policies={settings.policies}
          session={selectedSessionRecord}
          projectId={selectedProject}
          error={settings.error}
          refresh={settings.refresh}
          setError={settings.setError}
          onSessionUpdated={sessionNavigation.replaceSession}
        />
      )}
    </>
    </ChildProgressProvider>
  );
}
