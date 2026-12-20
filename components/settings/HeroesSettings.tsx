"use client";

import { ArrowLeft, Bot, Check, FileText, Loader2, Pencil, Plus, Search } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { modelOptions } from "@/components/graphs/types";
import { useT } from "@/components/LocaleProvider";
import { useOverlayLayer } from "@/hooks/useOverlayLayer";
import { SettingsLoading } from "@/components/settings/SettingsPrimitives";
import { HeroDiffDialog, HeroLeaveDialog } from "@/components/settings/HeroDialogs";
import { HeroStartPanel } from "@/components/settings/HeroStartPanel";
import { HeroToolsField } from "@/components/settings/HeroToolsField";
import { heroFromTemplate, type HeroTemplate } from "@/components/settings/hero-templates";
import type { ModelProfile } from "@/components/settings/types";
import { apiFetch, isSourceDigestConflict } from "@/lib/worker-api.client";
import {
  ROLE_CONTEXT_MODES, PERMISSION_CEILINGS,
  isValidHandle, slugifyHandle, nextDefaultMode, defaultHero, mergeSkillBindings,
  createSaveGate, mergeSavedDetail, heroSaveState, dirtyAfterRefusal, isModelRefAvailable,
  addAllowedTool, diffHeroDocuments,
  type HeroContextMode, type HeroDocument, type HeroDetail, type HeroSummary,
  type CatalogSkill, type SkillBinding, type ThinkingEffort,
} from "./hero-model";

// Re-export the model surface so existing importers (SettingsView and the unit
// tests) keep resolving these from HeroesSettings after the model split.
export {
  isValidHandle, slugifyHandle, nextDefaultMode, mergeSkillBindings,
  createSaveGate, mergeSavedDetail, heroSaveState, dirtyAfterRefusal, isModelRefAvailable,
  HERO_TOOL_REFERENCE, allowsEveryTool, addAllowedTool, diffHeroDocuments,
} from "./hero-model";
export type { SkillBinding, HeroSaveState } from "./hero-model";

export function HeroesSettings({ models, setError }: {
  models: ModelProfile[];
  setError: (value: string | null) => void;
}) {
  const t = useT();
  const options = useMemo(() => modelOptions(models), [models]);
  const [heroes, setHeroes] = useState<HeroSummary[]>([]);
  const [selected, setSelected] = useState<string | null>(null);
  const [detail, setDetail] = useState<HeroDetail | null>(null);
  // An unsaved new Hero. The "+" button opens this draft in the detail pane; the
  // first save POSTs it (creation), after which it becomes a normal detail. The
  // handle is derived from the name until the author overrides it by hand.
  const [draft, setDraft] = useState<HeroDocument | null>(null);
  // The template id the draft was seeded from, so the form can say where the
  // prompt and tools came from instead of presenting them as the author's own.
  const [draftTemplate, setDraftTemplate] = useState<string | null>(null);
  // The starting-point chooser is open ("+", or an empty catalog).
  const [choosing, setChoosing] = useState(false);
  // True once the catalog has answered at least once. Without it an empty
  // `heroes` array during the first fetch would flash the starting point at a
  // catalog that is merely still loading.
  const [loaded, setLoaded] = useState(false);
  const [handleTouched, setHandleTouched] = useState(false);
  const [skills, setSkills] = useState<CatalogSkill[]>([]);
  const [query, setQuery] = useState("");
  const [busy, setBusy] = useState<"loading" | "saving" | "creating" | "publishing" | null>(null);
  // Counts local-only text edits since the last accepted save; see heroSaveState.
  const [dirtyTick, setDirtyTick] = useState(0);
  const [conflict, setConflict] = useState(false);
  // Set when Back is pressed on a draft that has been typed into. Nothing else
  // holds a copy of a draft, so the way out asks first.
  const [leaving, setLeaving] = useState(false);
  const [diskDetail, setDiskDetail] = useState<HeroDetail | null>(null);
  // What the user currently sees. A save round trip adopts the Worker's digest but
  // never overwrites this, so text typed mid-save is what the next round submits.
  const latestDocument = useRef<HeroDocument | null>(null);
  const saveGate = useRef(createSaveGate());

  useOverlayLayer(diskDetail !== null, () => setDiskDetail(null));
  useOverlayLayer(leaving, () => setLeaving(false));

  const isDraft = draft !== null;
  const activeDoc = draft ?? detail?.document ?? null;

  const refresh = useCallback(async () => {
    const next = await apiFetch<HeroSummary[]>("/v1/global-heroes");
    setHeroes(next);
    setLoaded(true);
    return next;
  }, []);

  const openHero = useCallback(async (id: string) => {
    setBusy("loading");
    setSelected(id);
    setDraft(null);
    try {
      let loaded = await apiFetch<HeroDetail>(`/v1/global-heroes/${encodeURIComponent(id)}`);
      // The default mode is derived (first allowed mode in canonical order), but
      // an existing file may carry a default from the old free dropdown. Normalise
      // it once on open so the "Default" badge never contradicts where Runs
      // actually start. Best-effort: a refused PATCH keeps the loaded file and
      // the next mode toggle normalises it.
      const canonical = nextDefaultMode(loaded.document.context.allowedModes);
      if (loaded.document.context.defaultMode !== canonical) {
        try {
          const document = { ...loaded.document, context: { ...loaded.document.context, defaultMode: canonical } };
          loaded = await apiFetch<HeroDetail>(`/v1/global-heroes/${encodeURIComponent(id)}`, {
            method: "PATCH", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ expectedDigest: loaded.digest, document }),
          });
          setHeroes((current) => current.map((hero) => hero.id === loaded.id ? { ...hero, digest: loaded.digest } : hero));
        } catch { /* keep the loaded file as-is */ }
      }
      latestDocument.current = loaded.document;
      saveGate.current = createSaveGate();
      setDetail(loaded);
      setDirtyTick(0);
      setConflict(false);
      setDiskDetail(null);
      setError(null);
    } catch (reason) {
      setDetail(null);
      setError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  }, [setError]);

  useEffect(() => {
    let cancelled = false;
    const timer = window.setTimeout(() => {
      void refresh().then((items) => {
        const first = items.find((hero) => !hero.error);
        if (!cancelled && first) void openHero(first.id);
      }).catch((reason: unknown) => { if (!cancelled) setError((reason as Error).message); });
      void apiFetch<{ skills: CatalogSkill[] }>("/v1/skills")
        .then((result) => { if (!cancelled) setSkills(result.skills ?? []); })
        .catch(() => { if (!cancelled) setSkills([]); });
    }, 0);
    return () => { cancelled = true; window.clearTimeout(timer); };
  }, [openHero, refresh, setError]);

  // "+" opens a starting point rather than an inline id/name strip: the name is
  // typed in the detail pane and the handle is derived from it.
  const startDraft = (template?: HeroTemplate) => {
    if (!options[0]) { setError(t("settings.heroes.needModel")); return; }
    const modelRef = options[0].ref;
    setDraft(template
      ? heroFromTemplate(template, modelRef, {
        name: t(`settings.heroes.template.${template.id}.name`),
        description: t(`settings.heroes.template.${template.id}.desc`),
        prompt: t(`settings.heroes.template.${template.id}.prompt`),
      })
      : defaultHero("", "", modelRef));
    setDraftTemplate(template?.id ?? null);
    setChoosing(false);
    setHandleTouched(false);
    setSelected(null);
    setDetail(null);
    setDirtyTick(0);
    setConflict(false);
    setDiskDetail(null);
    setError(null);
  };

  const createHero = async () => {
    if (!draft) return;
    const name = draft.name.trim();
    const handle = draft.handle.trim();
    if (!name || !isValidHandle(handle)) { setError(t("settings.heroes.createInvalid")); return; }
    setBusy("creating");
    try {
      const created = await apiFetch<HeroDetail>("/v1/global-heroes", {
        method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ document: { ...draft, name, handle } }),
      });
      setDraft(null);
      setHandleTouched(false);
      latestDocument.current = created.document;
      saveGate.current = createSaveGate();
      setDetail(created);
      setDirtyTick(0);
      setSelected(created.id);
      await refresh();
      setError(null);
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  };

  // Saves serially under one gate. An edit made while a save is in flight is not
  // dropped: the gate records it and the loop submits the user's latest document
  // with the digest the previous round returned.
  const save = async (document: HeroDocument, digestOverride?: string) => {
    if (!detail) return;
    // A ref the catalog no longer lists is shown as unavailable in the select.
    // Saving it back (or letting a blur on another field commit it) would keep
    // the file on a model the reader cannot see chosen; require a real pick.
    if (!isModelRefAvailable(options, document.model.ref)) {
      setError(t("settings.heroes.modelUnavailableHint"));
      setDirtyTick(dirtyAfterRefusal);
      return;
    }
    const gate = saveGate.current;
    latestDocument.current = document;
    if (!gate.enter()) {
      gate.markEdited();
      return;
    }
    setBusy("saving");
    try {
      let expectedDigest = digestOverride ?? detail.digest;
      let pending = document;
      for (;;) {
        const updated = await apiFetch<HeroDetail>(`/v1/global-heroes/${encodeURIComponent(detail.id)}`, {
          method: "PATCH", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ expectedDigest, document: pending }),
        });
        expectedDigest = updated.digest;
        const editedWhileSaving = gate.takeEdited() ? latestDocument.current : null;
        const merged = mergeSavedDetail(updated, editedWhileSaving);
        setDetail(merged);
        setHeroes((current) => current.map((hero) => hero.id === updated.id ? { ...hero, name: updated.name, digest: updated.digest, error: undefined } : hero));
        setConflict(false);
        setDiskDetail(null);
        setError(null);
        if (!editedWhileSaving) {
          setDirtyTick(0);
          break;
        }
        pending = editedWhileSaving;
      }
    } catch (reason) {
      setConflict(isSourceDigestConflict(reason));
      setError((reason as Error).message);
      setDirtyTick(dirtyAfterRefusal);
    } finally {
      gate.leave();
      setBusy(null);
    }
  };

  const showDiff = async () => {
    if (!detail) return;
    try {
      setDiskDetail(await apiFetch<HeroDetail>(`/v1/global-heroes/${encodeURIComponent(detail.id)}`));
    } catch (reason) {
      setError((reason as Error).message);
    }
  };

  // Take the disk's digest, then write the reader's document over it on purpose.
  // The same choice the Graph's LocalHeroPanel offers: a conflict with only
  // "reload" leaves the reader's own edit with no way out except retyping it.
  const overwriteDisk = async () => {
    if (!detail || busy) return;
    const mine = latestDocument.current ?? detail.document;
    try {
      const latest = await apiFetch<HeroDetail>(`/v1/global-heroes/${encodeURIComponent(detail.id)}`);
      setDetail({ ...detail, digest: latest.digest });
      setConflict(false);
      setDiskDetail(null);
      await save(mine, latest.digest);
    } catch (reason) {
      setError((reason as Error).message);
    }
  };

  const publish = async () => {
    if (!detail || busy) return;
    setBusy("publishing");
    try {
      await apiFetch(`/v1/global-heroes/${encodeURIComponent(detail.id)}/publish`, { method: "POST" });
      setError(null);
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(null);
    }
  };

  const updateLocal = (update: (document: HeroDocument) => HeroDocument) => {
    if (draft) {
      const document = update(draft);
      latestDocument.current = document;
      setDraft(document);
      setDirtyTick((tick) => tick + 1);
      return;
    }
    if (!detail) return;
    const document = update(detail.document);
    latestDocument.current = document;
    // Tell the in-flight save that the text on screen moved on.
    saveGate.current.markEdited();
    setDetail({ ...detail, document });
    setDirtyTick((tick) => tick + 1);
  };
  const updateAndSave = (update: (document: HeroDocument) => HeroDocument) => {
    // A draft is not POSTed on every select change; creation is the explicit
    // "Create" action. Only an existing Hero auto-saves on select/checkbox.
    if (draft) { updateLocal(update); return; }
    if (!detail) return;
    const document = update(detail.document);
    latestDocument.current = document;
    saveGate.current.markEdited();
    setDetail({ ...detail, document });
    void save(document);
  };
  // Text fields commit on blur for an existing Hero; a draft stays local until
  // the author presses Create.
  const commitText = () => { if (!isDraft && detail) void save(detail.document); };

  const updateName = (name: string) => {
    if (draft) {
      const handle = handleTouched ? draft.handle : slugifyHandle(name);
      updateLocal((document) => ({ ...document, name, handle }));
      return;
    }
    updateLocal((document) => ({ ...document, name }));
  };
  const updateHandle = (handle: string) => {
    setHandleTouched(true);
    updateLocal((document) => ({ ...document, handle }));
  };
  const toggleContextMode = (mode: HeroContextMode, checked: boolean) => {
    updateAndSave((document) => {
      const allowedModes = checked
        ? ROLE_CONTEXT_MODES.filter((candidate) => candidate === mode || document.context.allowedModes.includes(candidate))
        : document.context.allowedModes.filter((candidate) => candidate !== mode);
      if (allowedModes.length === 0) return document;
      const defaultMode = nextDefaultMode(allowedModes);
      return { ...document, context: { ...document.context, allowedModes, defaultMode } };
    });
  };
  const toggleSkill = (id: string, checked: boolean) => {
    updateAndSave((document) => ({
      ...document,
      skills: checked
        ? mergeSkillBindings([...document.skills.map((binding) => binding.id), id], document.skills)
        : document.skills.filter((binding) => binding.id !== id),
    }));
  };
  const toggleTool = (name: string, checked: boolean) => {
    updateAndSave((document) => ({
      ...document,
      allowedTools: checked
        ? addAllowedTool(document.allowedTools, name)
        : document.allowedTools.filter((tool) => tool !== name),
    }));
  };
  const addTool = (name: string) => {
    if (!name) return;
    updateAndSave((document) => ({ ...document, allowedTools: addAllowedTool(document.allowedTools, name) }));
  };
  const setSkillMode = (id: string, mode: SkillBinding["mode"]) => {
    updateAndSave((document) => ({
      ...document,
      skills: document.skills.map((binding) => binding.id === id ? { ...binding, mode } : binding),
    }));
  };

  const visible = heroes.filter((hero) => `${hero.name} ${hero.id}`.toLowerCase().includes(query.trim().toLowerCase()));
  const saveState = heroSaveState(busy === "saving", dirtyTick);
  // Bound skills the catalog no longer lists still render, so a binding is never
  // silently dropped from the screen.
  const skillRows: CatalogSkill[] = [
    ...skills,
    ...(activeDoc?.skills ?? [])
      .filter((binding) => !skills.some((skill) => skill.skillId === binding.id))
      .map((binding) => ({ skillId: binding.id, name: binding.id, description: "" })),
  ];
  // The reference list first, then any name the document carries that the
  // registry does not know: a saved binding is never silently hidden, and the
  // author can still uncheck it.
  const allowedTools = activeDoc?.allowedTools ?? [];
  const identityValid = Boolean(draft && draft.name.trim() && isValidHandle(draft.handle.trim()));
  const modelUnavailable = activeDoc !== null && !isModelRefAvailable(options, activeDoc.model.ref);
  const canCreate = identityValid && Boolean(draft && isModelRefAvailable(options, draft.model.ref));
  const diffRows = activeDoc && diskDetail ? diffHeroDocuments(activeDoc, diskDetail.document) : [];
  // A draft starts with a default prompt and a derived handle, so "typed into" is
  // measured by the edit counter rather than by comparing against the defaults.
  const draftHasEdits = isDraft && dirtyTick > 0;
  const leave = () => { setSelected(null); setDetail(null); setDraft(null); setChoosing(false); setLeaving(false); };

  return (
    <div className={`global-heroes ${selected || isDraft || choosing ? "has-selection" : ""}`}>
      <aside className="global-heroes-list">
        <header><div><strong>{t("settings.heroes.catalog")}</strong><span>{t("settings.heroes.globalCount", { count: heroes.length })}</span></div><button type="button" onClick={() => { setChoosing(true); setDraft(null); setSelected(null); setDetail(null); }} aria-label={t("settings.heroes.addAria")}><Plus size={18} /></button></header>
        <label className="global-hero-search"><Search size={15} /><input value={query} onChange={(event) => setQuery(event.target.value)} placeholder={t("settings.heroes.searchPlaceholder")} /></label>
        <div role="listbox" aria-label={t("settings.heroes.listAria")}>
          {visible.map((hero) => <button key={hero.id} type="button" role="option" aria-selected={selected === hero.id} onClick={() => void openHero(hero.id)}><Bot size={17} /><span><strong>{hero.name}</strong><code>{hero.id}</code>{hero.error && <small>{hero.error}</small>}</span><FileText size={14} /></button>)}
          {visible.length === 0 && <div className="heroes-empty">{t("settings.heroes.empty")}</div>}
        </div>
      </aside>

      <section className="global-hero-detail">
        {!activeDoc && busy === "loading" && <div className="heroes-detail-empty"><SettingsLoading label={t("settings.heroes.loading")} /></div>}
        {!activeDoc && busy !== "loading" && (choosing || (loaded && heroes.length === 0)
          ? <HeroStartPanel onBlank={() => startDraft()} onTemplate={(template) => startDraft(template)} onCancel={heroes.length === 0 ? undefined : () => setChoosing(false)} />
          : <div className="heroes-detail-empty"><Bot size={26} /> {t("settings.heroes.selectOrCreate")}</div>)}
        {activeDoc && <>
          <header className="global-hero-commandbar">
            <button type="button" className="global-hero-back" onClick={() => { if (draftHasEdits) setLeaving(true); else leave(); }}><ArrowLeft size={17} /> {t("settings.heroes.back")}</button>
            <div><strong>{activeDoc.name || t("settings.heroes.newHero")}</strong>{!isDraft && detail && <code>{detail.path}</code>}</div>
            <div className="global-hero-command-actions">
              {isDraft ? <>
                <span className="is-dirty"><Pencil size={14} /> {t("settings.heroes.unsaved")}</span>
                <button type="button" onClick={() => void createHero()} disabled={busy === "creating" || !canCreate}>{busy === "creating" ? t("settings.heroes.creating") : t("settings.heroes.create")}</button>
              </> : conflict ? <>
                <span className="hero-conflict-state">{t("settings.heroes.fileChanged")}</span>
                <button type="button" onClick={() => void showDiff()}>{t("settings.heroes.diff")}</button>
                <button type="button" onClick={() => void overwriteDisk()}>{t("settings.heroes.keepMine")}</button>
                <button type="button" onClick={() => detail && void openHero(detail.id)}>{t("settings.heroes.reload")}</button>
              </> : saveState === "saving" ? <span className="is-saving"><Loader2 className="spin" size={14} /> {t("settings.heroes.saving")}</span>
                : saveState === "unsaved" ? <span className="is-dirty"><Pencil size={14} /> {t("settings.heroes.unsaved")}</span>
                : <span><Check size={14} /> {t("settings.heroes.saved")}</span>}
              {!isDraft && <button type="button" onClick={() => void publish()} disabled={Boolean(busy) || conflict}>{busy === "publishing" ? t("settings.heroes.publishing") : t("settings.heroes.publish")}</button>}
            </div>
          </header>
          <div className="global-hero-form">
            {draftTemplate && <p className="global-hero-template-origin">{t("settings.heroes.start.templateOrigin", { name: t(`settings.heroes.template.${draftTemplate}.name`) })}</p>}
            <section><h3>{t("settings.heroes.identity")}</h3><div className="global-hero-identity">
              <label>{t("settings.heroes.name")}<input value={activeDoc.name} onChange={(event) => updateName(event.target.value)} onBlur={commitText} placeholder={t("settings.heroes.namePlaceholder")} /></label>
              <label>{t("settings.heroes.description")}<input value={activeDoc.description} onChange={(event) => updateLocal((document) => ({ ...document, description: event.target.value }))} onBlur={commitText} placeholder={t("settings.heroes.descriptionPlaceholder")} /></label>
              <label>{t("settings.heroes.handle")}
                {isDraft
                  ? <input value={activeDoc.handle} onChange={(event) => updateHandle(event.target.value)} placeholder={t("settings.heroes.handlePlaceholder")} aria-describedby={identityValid ? "hero-handle-hint" : "hero-handle-hint hero-create-hint"} />
                  : <input value={activeDoc.handle} disabled aria-describedby="hero-handle-hint" />}
              </label>
              <span id="hero-handle-hint" className="global-hero-hint">{t("settings.heroes.handleHint")}</span>
              {/* Explains the disabled Create button instead of leaving it dead. */}
              {isDraft && !identityValid && <span id="hero-create-hint" className="global-hero-hint is-invalid">{t("settings.heroes.createInvalid")}</span>}
            </div></section>
            <section><h3>{t("settings.heroes.runtime")}</h3><div className="global-hero-grid">
              <label className="wide">{t("settings.heroes.model")}<select value={activeDoc.model.ref} onChange={(event) => updateAndSave((document) => ({ ...document, model: { ...document.model, ref: event.target.value } }))}>
                {/* The stored ref may have left the catalog. Show it as unavailable
                  instead of letting the select fall back to the first option. */}
                {modelUnavailable && <option value={activeDoc.model.ref} disabled>{t("settings.heroes.modelUnavailableOption", { ref: activeDoc.model.ref })}</option>}
                {options.map((option) => <option key={option.ref} value={option.ref}>{option.label} · {option.ref}</option>)}
              </select><span className="global-hero-hint">{t("settings.heroes.modelHint")}</span></label>
              {modelUnavailable && <span className="global-hero-hint is-invalid wide">{t("settings.heroes.modelUnavailableHint")}</span>}
              <label>{t("settings.heroes.thinking")}<select value={activeDoc.model.thinkingEffort} onChange={(event) => updateAndSave((document) => ({ ...document, model: { ...document.model, thinkingEffort: event.target.value as ThinkingEffort } }))}>{(["default", "low", "medium", "high"] as const).map((effort) => <option key={effort}>{effort}</option>)}</select><span className="global-hero-hint">{t("settings.heroes.thinkingHint")}</span></label>
              {/* Ordered by strictness, and labelled with the same names the composer chip uses:
                a Hero's ceiling and a Run's mode are the same three values. The three are
                laid out side by side and the chosen one's behaviour is spelled out below,
                because "discuss / ask / auto" only means something next to its sentence.
                Toggle buttons, not a radio group: each is tabbable, so no arrow-key
                handler is owed to the pattern. */}
              <div className="global-hero-ceiling" role="group" aria-label={t("settings.heroes.permissionCeiling")}>
                <span>{t("settings.heroes.permissionCeiling")}</span>
                <div className="global-hero-ceiling-segments">
                  {PERMISSION_CEILINGS.map((mode) => <button key={mode} type="button" aria-pressed={activeDoc.permissionCeiling === mode} onClick={() => updateAndSave((document) => ({ ...document, permissionCeiling: mode }))}>{t(`permission.${mode}`)}</button>)}
                </div>
                <p className="global-hero-hint">{t(`permission.${activeDoc.permissionCeiling}.description`)}</p>
              </div>
              <div className="global-hero-skills wide">
                <span>{t("settings.heroes.skills")}</span>
                {skillRows.length === 0 ? <p className="global-hero-hint">{t("settings.heroes.skillsEmpty")}</p> : (
                  <div className="global-hero-skill-list" role="group" aria-label={t("settings.heroes.skills")}>
                    {skillRows.map((skill) => {
                      const binding = activeDoc.skills.find((candidate) => candidate.id === skill.skillId);
                      const checked = Boolean(binding);
                      return <div key={skill.skillId} className="global-hero-skill">
                        <label className="global-hero-mode"><input type="checkbox" checked={checked} onChange={(event) => toggleSkill(skill.skillId, event.target.checked)} />{skill.name || skill.skillId}</label>
                        {checked && binding && <select value={binding.mode} aria-label={`${skill.name || skill.skillId} — ${t("settings.heroes.skillModeAria")}`} onChange={(event) => setSkillMode(skill.skillId, event.target.value as SkillBinding["mode"])}>
                          <option value="available">{t("settings.heroes.skillAvailable")}</option>
                          <option value="preload">{t("settings.heroes.skillPreload")}</option>
                        </select>}
                      </div>;
                    })}
                  </div>
                )}
                <p className="global-hero-hint">{t("settings.heroes.skillsHint")}</p>
              </div>
            </div></section>
            <section><h3>{t("settings.heroes.executionContext")}</h3><div className="global-hero-grid">
              <div className="global-hero-modes wide">
                <span>{t("settings.heroes.allowedModes")}</span>
                <div role="group" aria-label={t("settings.heroes.allowedModesAria")}>
                  {ROLE_CONTEXT_MODES.map((mode) => {
                    const checked = activeDoc.context.allowedModes.includes(mode);
                    const isDefault = checked && mode === nextDefaultMode(activeDoc.context.allowedModes);
                    return <span key={mode} className="global-hero-mode-wrap">
                      <label className="global-hero-mode"><input type="checkbox" checked={checked} disabled={checked && activeDoc.context.allowedModes.length === 1} onChange={(event) => toggleContextMode(mode, event.target.checked)} />{t(`settings.heroes.mode.${mode}`)}</label>
                      {isDefault && <span className="global-hero-default-badge">{t("settings.heroes.defaultBadge")}</span>}
                    </span>;
                  })}
                </div>
                <p className="global-hero-hint">{t("settings.heroes.modesHint")}</p>
              </div>
            </div></section>
            <section><h3>{t("settings.heroes.tools")}</h3><div className="global-hero-grid">
              <HeroToolsField allowedTools={allowedTools} onToggle={toggleTool} onAdd={addTool} />
            </div></section>
            <section><h3>{t("settings.heroes.prompt")}</h3><label className="global-hero-prompt"><span className="global-hero-hint">{t("settings.heroes.promptHint")}</span><textarea aria-label={t("settings.heroes.promptAria")} value={activeDoc.prompt} onChange={(event) => updateLocal((document) => ({ ...document, prompt: event.target.value }))} onBlur={commitText} /></label></section>
          </div>
          {leaving && <HeroLeaveDialog onKeepEditing={() => setLeaving(false)} onDiscard={leave} />}
          {diskDetail && <HeroDiffDialog rows={diffRows} onClose={() => setDiskDetail(null)} />}
        </>}
      </section>
    </div>
  );
}
