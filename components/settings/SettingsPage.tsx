"use client";

import { ArrowLeft, Database, FileText, Layers, Package, Plug, Search, Settings2, Shield, Sparkles, X } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useT } from "@/components/LocaleProvider";
import { useOverlayLayer } from "@/hooks/useOverlayLayer";
import { filterSettingsTabs, settingsTabSearch, type SettingsTabSearch } from "@/lib/settings-search";
import { groupSettingsTabs } from "@/lib/settings-nav";
import { ContextSettings } from "@/components/settings/ContextSettings";
import { GeneralSettings } from "@/components/settings/GeneralSettings";
import { PacksPanel } from "./PacksPanel";
import { McpSettings } from "@/components/settings/McpSettings";
import { SkillsSettings } from "@/components/settings/SkillsSettings";
import { ModelsSettings } from "@/components/settings/ModelsSettings";
import { PoliciesSettings } from "@/components/settings/PoliciesSettings";
import { TemplatesSettings } from "@/components/settings/TemplatesSettings";
import { SettingsStatusBadge, SettingsStatusProvider, useSettingsStatus } from "@/components/settings/SettingsStatus";
import type { ModelProfile, PolicyProfile, ProviderProfile, Session, SettingsTab } from "@/components/settings/types";

interface TabItem extends SettingsTabSearch {
  id: SettingsTab;
  icon: React.ReactNode;
}

function tabIcon(id: SettingsTab) {
  switch (id) {
    case "general": return <Settings2 size={15} aria-hidden="true" />;
    case "models": return <Database size={15} aria-hidden="true" />;
    case "policies": return <Shield size={15} aria-hidden="true" />;
    case "context": return <Layers size={15} aria-hidden="true" />;
    case "templates": return <FileText size={15} aria-hidden="true" />;
    case "mcp": return <Plug size={15} aria-hidden="true" />;
    case "skills": return <Sparkles size={15} aria-hidden="true" />;
    case "packs": return <Package size={15} aria-hidden="true" />;
  }
}

export function SettingsPage({ onClose, initialTab, providers, models, policies, session, refresh, error, setError,
  onSessionUpdated, projectId }: {
  onClose: () => void;
  /** Section to land on when the page opens; defaults to the first tab
   *  (dsh: the trigger reopens on the first nav row; onboarding targets a
   *  specific section explicitly). */
  initialTab?: SettingsTab;
  providers: ProviderProfile[];
  models: ModelProfile[];
  policies: PolicyProfile[];
  session?: Session;
  refresh: () => Promise<void>;
  error: string | null;
  setError: (value: string | null) => void;
  onSessionUpdated: (session: Session) => void;
  projectId: string | null;
}) {
  return (
    /* Keyed by the opening section: the body remounts on every open, so
       the active tab resets exactly like dsh (close clears the section;
       the trigger reopens on the first nav row, onboarding re-targets). */
    <SettingsStatusProvider>
      <SettingsPageBody
        key={initialTab ?? "general"}
        initialTab={initialTab}
        onClose={onClose}
        providers={providers}
        models={models}
        policies={policies}
        session={session}
        refresh={refresh}
        error={error}
        setError={setError}
        onSessionUpdated={onSessionUpdated}
        projectId={projectId}
      />
    </SettingsStatusProvider>
  );
}

function SettingsPageBody({ onClose, initialTab, providers, models, policies, session, refresh, error, setError,
  onSessionUpdated, projectId }: {
  onClose: () => void;
  initialTab?: SettingsTab;
  providers: ProviderProfile[];
  models: ModelProfile[];
  policies: PolicyProfile[];
  session?: Session;
  refresh: () => Promise<void>;
  error: string | null;
  setError: (value: string | null) => void;
  onSessionUpdated: (session: Session) => void;
  projectId: string | null;
}) {
  const t = useT();
  const { markError } = useSettingsStatus();
  const reportError = useCallback((value: string | null) => {
    setError(value);
    if (value) markError(value);
  }, [setError, markError]);
  const [activeTab, setActiveTab] = useState<SettingsTab>(initialTab ?? "general");
  const [query, setQuery] = useState("");
  const backRef = useRef<HTMLButtonElement>(null);
  const mobileBackRef = useRef<HTMLButtonElement>(null);
  const searchRef = useRef<HTMLInputElement>(null);

  useOverlayLayer(true, onClose);

  useEffect(() => {
    // The rail back button is display:none at ≤640px, where the header's
    // mobile back arrow is the visible exit; focus must land on a shown control.
    const focusBack = window.requestAnimationFrame(() => {
      const target = window.matchMedia("(max-width: 640px)").matches ? mobileBackRef : backRef;
      target.current?.focus();
    });
    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
        event.preventDefault();
        searchRef.current?.focus();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => {
      window.cancelAnimationFrame(focusBack);
      window.removeEventListener("keydown", onKeyDown);
    };
  }, []);

  // Every row carries its English text as well as the localized text, so a
  // query in either language finds the section (see lib/settings-search.ts).
  const tabItem = (id: SettingsTab, descriptionKey = `settings.tabs.${id}.description`): TabItem => ({
    id,
    ...settingsTabSearch(t, `settings.tabs.${id}.label`, descriptionKey),
    icon: tabIcon(id),
  });
  const tabs: TabItem[] = [
    tabItem("general"),
    tabItem("models"),
    tabItem("policies"),
    tabItem("context", session ? "settings.tabs.context.descriptionWithSession" : "settings.tabs.context.description"),
    tabItem("templates"),
    tabItem("mcp"),
    tabItem("skills"),
    tabItem("packs"),
  ];

  const visibleTabs = filterSettingsTabs(tabs, query);
  const activeTabIndex = Math.max(0, visibleTabs.findIndex((tab) => tab.id === activeTab));
  // A query that matches nothing renders no rail at all, so the panel has no
  // tab left to name itself after.
  const activeTabRendered = visibleTabs.some((tab) => tab.id === activeTab);

  const onSearchChange = (value: string) => {
    setQuery(value);
    const needle = value.trim().toLowerCase();
    if (needle === "") return;
    const matches = filterSettingsTabs(tabs, value);
    if (matches.length > 0 && !matches.some((tab) => tab.id === activeTab)) {
      setActiveTab(matches[0].id);
    }
  };

  return (
    <div className="settings-page" role="region" aria-label={t("settings.dialog.title")}>
      {/* Navigation rail: back link, search, grouped tabs. The tablist owns
          only tabs — back/search are rail chrome, not tablist children. */}
      <div className="settings-page-rail">
        <button ref={backRef} type="button" className="settings-page-back" onClick={onClose}>
          <ArrowLeft size={15} aria-hidden="true" /> {t("settings.page.back")}
        </button>
        <label className="settings-page-search">
          <Search size={14} aria-hidden="true" />
          <input
            ref={searchRef}
            type="text"
            value={query}
            placeholder={t("settings.search.placeholder")}
            aria-label={t("settings.search.aria")}
            onChange={(event) => onSearchChange(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "Escape" && query !== "" && !event.nativeEvent.isComposing) {
                event.preventDefault();
                event.stopPropagation();
                setQuery("");
                return;
              }
              if (event.key === "Enter" && visibleTabs.length > 0) {
                event.preventDefault();
                setActiveTab(visibleTabs[0].id);
              }
            }}
          />
          {query !== "" && (
            <button type="button" aria-label={t("settings.search.clear")} onClick={() => setQuery("")}>
              <X size={12} aria-hidden="true" />
            </button>
          )}
        </label>
        {visibleTabs.length === 0 && <div className="settings-page-empty">{t("settings.search.empty", { query: query.trim() })}</div>}
        <div className="settings-page-tabs" role="tablist" aria-label={t("settings.dialog.sectionsAria")}>
        {groupSettingsTabs(visibleTabs).map(({ group, tabs: groupTabs }) => (
          <div key={group.id} className="settings-page-group" role="presentation">
            <div className="settings-page-grouptitle" aria-hidden="true">{t(group.labelKey)}</div>
            {groupTabs.map((tab) => {
              const active = activeTab === tab.id;
              return (
                <button
                  key={tab.id}
                  type="button"
                  onClick={() => setActiveTab(tab.id)}
                  onKeyDown={(event) => {
                    // Keys move from the active tab, the only tab in the tab
                    // order, never from whichever node happened to get focus.
                    let nextIndex: number | null = null;
                    if (event.key === "ArrowRight" || event.key === "ArrowDown") nextIndex = (activeTabIndex + 1) % visibleTabs.length;
                    if (event.key === "ArrowLeft" || event.key === "ArrowUp") nextIndex = (activeTabIndex - 1 + visibleTabs.length) % visibleTabs.length;
                    if (event.key === "Home") nextIndex = 0;
                    if (event.key === "End") nextIndex = visibleTabs.length - 1;
                    if (nextIndex === null) return;
                    event.preventDefault();
                    const nextTab = visibleTabs[nextIndex];
                    setActiveTab(nextTab.id);
                    window.requestAnimationFrame(() => document.getElementById(`settings-tab-${nextTab.id}`)?.focus());
                  }}
                  className={`settings-page-tab ${active ? "active" : ""}`}
                  role="tab"
                  id={`settings-tab-${tab.id}`}
                  aria-selected={active}
                  // Only the active tab's panel is mounted, so only it can name
                  // a target: an aria-controls on an inactive tab would point
                  // at an element that does not exist.
                  aria-controls={active ? `settings-panel-${tab.id}` : undefined}
                  tabIndex={active ? 0 : -1}
                >
                  <span className="settings-tab-icon">
                    {tab.icon}
                  </span>
                  <span className="settings-tab-label">{tab.label}</span>
                </button>
              );
            })}
          </div>
        ))}
        </div>
      </div>

      {/* Content panel: independent rounded card next to the rail. */}
      <div className="settings-page-content">
        <div className="settings-page-header">
          <div className="settings-page-actions">
            <SettingsStatusBadge />
            {/* Mobile-only current-section title, shown in the top bar on
                ≤640px where the rail collapses to a bottom pill strip. */}
            <span id="settings-page-current" className="settings-page-current">
              {tabs.find((tab) => tab.id === activeTab)?.label}
            </span>
          </div>
          <button ref={mobileBackRef} type="button" className="settings-page-back-mobile" title={t("settings.page.back")} aria-label={t("settings.page.back")} onClick={onClose}>
            <ArrowLeft size={16} aria-hidden="true" />
          </button>
        </div>
        {error && (
          <div className="error-bar" role="alert">
            <span>{error}</span>
            <button type="button" onClick={() => setError(null)} aria-label={t("settings.dialog.dismissError")}>
              <X size={15} aria-hidden="true" />
            </button>
          </div>
        )}
        <div
          className="settings-page-panel"
          role="tabpanel"
          id={`settings-panel-${activeTab}`}
          aria-labelledby={activeTabRendered ? `settings-tab-${activeTab}` : undefined}
        >
          {activeTab === "general" && (
            <div className="settings-tab-scroll">
              <GeneralSettings />
            </div>
          )}
          {activeTab === "models" && (
            <div className="settings-tab-scroll">
              <ModelsSettings providers={providers} models={models} refresh={refresh} setError={reportError} />
            </div>
          )}
          {activeTab === "policies" && (
            <div className="settings-tab-scroll">
              <PoliciesSettings policies={policies} models={models} refresh={refresh} setError={reportError} />
            </div>
          )}
          {activeTab === "context" && (
            <div className="settings-tab-scroll">
              <ContextSettings
                policies={policies} models={models} session={session}
                refresh={refresh} setError={reportError}
                onSessionUpdated={onSessionUpdated}
              />
            </div>
          )}
          {activeTab === "templates" && (
            <div className="settings-tab-scroll">
              <TemplatesSettings projectId={projectId} setError={reportError} />
            </div>
          )}
          {activeTab === "mcp" && (
            <div className="settings-tab-scroll">
              <McpSettings projectId={projectId} setError={reportError} />
            </div>
          )}
          {activeTab === "skills" && (
            <div className="settings-tab-scroll">
              <SkillsSettings projectId={projectId} setError={reportError} />
            </div>
          )}
          {activeTab === "packs" && (
            <div className="settings-tab-scroll">
              <PacksPanel setError={reportError} />
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
