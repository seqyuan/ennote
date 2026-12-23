"use client";

import { Bot } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { modelOptions } from "@/components/graphs/types";
import { useT } from "@/components/LocaleProvider";
import { useOverlayLayer } from "@/hooks/useOverlayLayer";
import { SettingsLoading } from "@/components/settings/SettingsPrimitives";
import { HeroConfirmDialog, HeroDiffDialog, HeroLeaveDialog } from "@/components/settings/HeroDialogs";
import { HeroCatalogList } from "@/components/settings/HeroCatalogList";
import { HeroStartPanel } from "@/components/settings/HeroStartPanel";
import { HeroBuilderPanel } from "@/components/settings/HeroBuilderPanel";
import { HeroToolsField } from "@/components/settings/HeroToolsField";
import { HeroContextModesField } from "@/components/settings/HeroContextModesField";
import { HeroRuntimeFields } from "@/components/settings/HeroRuntimeFields";
import { HeroCommandBar } from "@/components/settings/HeroCommandBar";
import { HeroIdentityFields } from "@/components/settings/HeroIdentityFields";
import { heroFromTemplate, type HeroTemplate } from "@/components/settings/hero-templates";
import type { ModelProfile } from "@/components/settings/types";
import { apiFetch, isSourceDigestConflict } from "@/lib/worker-api.client";
import { HeroDelegationControl, type HeroDelegationState } from "./HeroDelegationControl";
import { HeroBudgetField } from "./HeroBudgetField";
import { useHeroExport } from "./hero-export";
import { consumeHeroDraft, onHeroDraftOffered } from "./hero-draft-handoff";
import {
  HERO_CONTEXT_MODES,
  isValidHandle, slugifyHandle, nextDefaultMode, defaultHero, mergeSkillBindings,
  createSaveGate, mergeSavedDetail, heroSaveState, dirtyAfterRefusal, isModelRefAvailable,
  addAllowedTool, diffHeroDocuments,
  type HeroContextMode, type HeroDocument, type HeroDetail, type HeroSummary,
  type CatalogSkill, type SkillBinding,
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
  // The draft was seeded by the Hero Builder rather than a template; the origin
  // banner says so, and the seed went through the same unsaved-draft flow.
  const [draftGenerated, setDraftGenerated] = useState(false);
  // The conversational builder is open in the detail pane.
  const [generating, setGenerating] = useState(false);
  // Held across the view so re-entering Generate resumes the same conversation.
  const [builderThreadId, setBuilderThreadId] = useState<string | null>(null);
  // The starting-point chooser is open ("+", or an empty catalog).
  const [choosing, setChoosing] = useState(false);
  // True once the catalog has answered at least once. Without it an empty
  // `heroes` array during the first fetch would flash the starting point at a
  // catalog that is merely still loading.
  const [loaded, setLoaded] = useState(false);
  // The list's Archive filter. Archived Heroes live in their own directory and
  // are read by a separate query, so this swaps what the aside shows rather than
  // filtering an array.
  const [archived, setArchived] = useState(false);
  const [delegationState, setDelegationState] = useState<HeroDelegationState | null>(null);
  const heroExport = useHeroExport(setError);
  // Set while the archive confirmation is open.
  const [archiving, setArchiving] = useState(false);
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
    setDelegationState(null);
    setBusy("loading");
    setSelected(id);
    setDraft(null);
    setDraftGenerated(false);
    setGenerating(false);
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

  // The clears every "start something new" path shares, so a draft or conversation starts clean.
  const clearEditor = () => { setSelected(null); setDetail(null); setConflict(false); setDiskDetail(null); setError(null); };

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
    setDraftGenerated(false);
    setGenerating(false);
    setChoosing(false);
    setHandleTouched(false);
    setDirtyTick(0);
    clearEditor();
  };

  // The builder entry: no model means no generation, but manual authoring is
  // untouched. The thread id is kept so re-entering Generate resumes the talk.
  const startGenerate = () => {
    if (!options[0]) { setError(t("settings.heroes.needModel")); return; }
    setGenerating(true);
    setChoosing(false);
    setDraft(null);
    setDraftTemplate(null);
    setDraftGenerated(false);
    clearEditor();
  };

  // Continue configuration: the proposal becomes an unsaved draft through the
  // same flow a template uses. Nothing is POSTed until the author presses Create.
  // A temporary Hero offered from the conversation opens as an UNSAVED draft;
  // the author still presses Create. An empty model ref (inline inherited the
  // parent model) is filled with the default model on open.
  const acceptOfferedDraft = (document: HeroDocument) => {
    const modelRef = document.model.ref || options[0]?.ref;
    if (!modelRef) { setError(t("settings.heroes.needModel")); return; }
    startGeneratedDraft({ ...document, model: { ...document.model, ref: modelRef } });
  };
  useEffect(() => {
    const offered = consumeHeroDraft();
    if (offered) acceptOfferedDraft(offered);
    return onHeroDraftOffered(acceptOfferedDraft);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const startGeneratedDraft = (document: HeroDocument) => {
    setDraft(document);
    setDraftTemplate(null);
    setDraftGenerated(true);
    setGenerating(false);
    setHandleTouched(true);
    setDirtyTick(0);
    clearEditor();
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

  // Archiving takes the Hero out of the composer and out of new Runs; the Runs
  // that already started keep the configuration they froze, so there is no
  // count to interrupt — the confirmation says exactly that.
  const archive = async () => {
    if (!detail || busy) return;
    setArchiving(false);
    setBusy("publishing");
    try {
      await apiFetch(`/v1/global-heroes/${encodeURIComponent(detail.id)}/archive`, { method: "POST" });
      setError(null);
      setSelected(null);
      setDetail(null);
      await refresh();
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(null);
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
        ? HERO_CONTEXT_MODES.filter((candidate) => candidate === mode || document.context.allowedModes.includes(candidate))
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
  const leave = () => { setSelected(null); setDetail(null); setDraft(null); setDraftGenerated(false); setGenerating(false); setChoosing(false); setLeaving(false); setDelegationState(null); };

  return (
    <div className={`global-heroes ${selected || isDraft || choosing || generating ? "has-selection" : ""}`}>
      <HeroCatalogList count={heroes.length} archived={archived} query={query} visible={visible} selected={selected}
        onAdd={() => { setChoosing(true); setDraft(null); setSelected(null); setDetail(null); }}
        onFilterActive={() => setArchived(false)}
        onFilterArchived={() => { setArchived(true); setSelected(null); setDetail(null); setDraft(null); setChoosing(false); }}
        onQuery={setQuery} onOpen={(id) => void openHero(id)} onError={setError} onChanged={() => void refresh()} />

      <section className="global-hero-detail">
        {!activeDoc && busy === "loading" && !generating && <div className="heroes-detail-empty"><SettingsLoading label={t("settings.heroes.loading")} /></div>}
        {generating && <HeroBuilderPanel models={options} threadId={builderThreadId} onThreadId={setBuilderThreadId}
          onContinue={startGeneratedDraft} onBack={() => { setGenerating(false); setChoosing(true); }} setError={setError} />}
        {!activeDoc && busy !== "loading" && !generating && (choosing || (loaded && heroes.length === 0)
          ? <HeroStartPanel onBlank={() => startDraft()} onTemplate={(template) => startDraft(template)} onGenerate={startGenerate} onCancel={heroes.length === 0 ? undefined : () => setChoosing(false)} />
          : <div className="heroes-detail-empty"><Bot size={26} /> {t("settings.heroes.selectOrCreate")}</div>)}
        {activeDoc && <>
          <HeroCommandBar
            name={activeDoc.name}
            path={detail?.path}
            isDraft={isDraft}
            canCreate={canCreate}
            busy={busy}
            conflict={conflict}
            saveState={saveState}
            onBack={() => { if (draftHasEdits) setLeaving(true); else leave(); }}
            onCreate={() => void createHero()}
            onShowDiff={() => void showDiff()}
            onOverwrite={() => void overwriteDisk()}
            onReload={() => detail && void openHero(detail.id)}
            onPublish={() => void publish()}
            onExport={() => detail && void heroExport.request(detail.id)}
            onArchive={() => setArchiving(true)}
          />
          <div className="global-hero-form">
            {detail && !isDraft && delegationState && !delegationState.enabled &&
              <p className="global-hero-delegation-banner" role="status">{t("settings.heroes.delegation.disabledBanner")}</p>}
            {draftGenerated && <p className="global-hero-template-origin">{t("settings.heroes.start.generatedOrigin")}</p>}
            {draftTemplate && <p className="global-hero-template-origin">{t("settings.heroes.start.templateOrigin", { name: t(`settings.heroes.template.${draftTemplate}.name`) })}</p>}
            <section><h3>{t("settings.heroes.identity")}</h3><div className="global-hero-identity">
              <HeroIdentityFields
                document={activeDoc}
                isDraft={isDraft}
                identityValid={identityValid}
                onNameChange={updateName}
                onDescriptionChange={(value) => updateLocal((document) => ({ ...document, description: value }))}
                onHandleChange={updateHandle}
                onCommitText={commitText}
                onAvatarChange={(update) => updateAndSave((document) => ({ ...document, ...update }))}
              />
            </div></section>
            <HeroRuntimeFields document={activeDoc} options={options} skills={skills} modelUnavailable={modelUnavailable}
              onSave={updateAndSave} onToggleSkill={toggleSkill} onSkillMode={setSkillMode} />
            <section><h3>{t("settings.heroes.executionContext")}</h3><div className="global-hero-grid">
              <HeroContextModesField allowedModes={activeDoc.context.allowedModes} onToggle={toggleContextMode} />
            </div></section>
            <section><h3>{t("settings.heroes.tools")}</h3><div className="global-hero-grid">
              <HeroToolsField allowedTools={allowedTools} onToggle={toggleTool} onAdd={addTool} />
            </div></section>
            {detail && !isDraft && <section><h3>{t("settings.heroes.delegation.title")}</h3><div className="global-hero-grid">
              <HeroDelegationControl key={detail.id} heroId={detail.id} onState={setDelegationState} onError={setError} />
            </div></section>}
            <section><h3>{t("settings.heroes.budget.title")}</h3><div className="global-hero-grid">
              <HeroBudgetField budget={activeDoc.delegation.budgetCeiling}
                onChange={(budgetCeiling) => updateAndSave((document) => ({ ...document, delegation: { ...document.delegation, budgetCeiling } }))} />
            </div></section>
            <section><h3>{t("settings.heroes.prompt")}</h3><label className="global-hero-prompt"><span className="global-hero-hint">{t("settings.heroes.promptHint")}</span><textarea aria-label={t("settings.heroes.promptAria")} value={activeDoc.prompt} onChange={(event) => updateLocal((document) => ({ ...document, prompt: event.target.value }))} onBlur={commitText} /></label></section>
          </div>
          {leaving && <HeroLeaveDialog onKeepEditing={() => setLeaving(false)} onDiscard={leave} />}
          {archiving && activeDoc && <HeroConfirmDialog title={t("settings.heroes.archiveTitle", { name: activeDoc.name })}
            body={t("settings.heroes.archiveBody")} confirmLabel={t("settings.heroes.archive")}
            onConfirm={() => void archive()} onCancel={() => setArchiving(false)} />}
          {diskDetail && <HeroDiffDialog rows={diffRows} onClose={() => setDiskDetail(null)} />}
          {heroExport.payload && <HeroConfirmDialog title={t("settings.heroes.exportTitle")}
            body={t("settings.heroes.exportBody", { filename: heroExport.payload.filename, digest: heroExport.payload.digest })}
            confirmLabel={t("settings.heroes.exportDownload")} onConfirm={heroExport.confirm} onCancel={heroExport.cancel} />}
        </>}
      </section>
    </div>
  );
}
