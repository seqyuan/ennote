"use client";

import { Bot, ChevronDown, ChevronRight, Plus, Sparkles } from "lucide-react";
import { useState } from "react";
import { useT } from "@/components/LocaleProvider";
import { HERO_TEMPLATES, type HeroTemplate } from "./hero-templates";

/**
 * The starting point for a new Hero: a blank one, or a template.
 *
 * A template is a starting point, not a promise — picking one seeds a draft the
 * author still has to Create, and the prompt it brings is shown before it is
 * taken, so "start from template" is never a surprise about what the Hero will
 * be told to do.
 */
export function HeroStartPanel({ onBlank, onTemplate, onGenerate, onCancel }: {
  onBlank: () => void;
  onTemplate: (template: HeroTemplate) => void;
  onGenerate: () => void;
  onCancel?: () => void;
}) {
  const t = useT();
  const [expanded, setExpanded] = useState<string | null>(null);

  return (
    <div className="hero-start">
      <header>
        <div>
          <strong>{t("settings.heroes.start.title")}</strong>
          <p className="global-hero-hint">{t("settings.heroes.start.desc")}</p>
        </div>
        {onCancel && <button type="button" onClick={onCancel}>{t("settings.heroes.start.cancel")}</button>}
      </header>
      <div className="hero-start-rows" role="group" aria-label={t("settings.heroes.start.title")}>
        <button type="button" className="hero-start-row" onClick={onGenerate}>
          <Sparkles size={17} />
          <span>
            <strong>{t("settings.heroes.start.generate")}</strong>
            <small>{t("settings.heroes.start.generateDesc")}</small>
          </span>
          <ChevronRight size={16} />
        </button>
        <button type="button" className="hero-start-row" onClick={onBlank}>
          <Plus size={17} />
          <span>
            <strong>{t("settings.heroes.start.blank")}</strong>
            <small>{t("settings.heroes.start.blankDesc")}</small>
          </span>
          <ChevronRight size={16} />
        </button>
        {HERO_TEMPLATES.map((template) => {
          const open = expanded === template.id;
          return (
            <div key={template.id} className="hero-start-template">
              <div className="hero-start-row">
                {/* The row itself uses the template; the arrow only previews it,
                    so opening the preview can never be mistaken for choosing. */}
                <button type="button" className="hero-start-row-main" onClick={() => onTemplate(template)} aria-label={t("settings.heroes.start.useTemplate", { name: t(`settings.heroes.template.${template.id}.name`) })}>
                  <Bot size={17} />
                  <span>
                    <strong>{t(`settings.heroes.template.${template.id}.name`)}</strong>
                    <small>{t(`settings.heroes.template.${template.id}.desc`)}</small>
                  </span>
                </button>
                <button type="button" className="hero-start-disclosure" aria-expanded={open} aria-label={t("settings.heroes.start.toggleDetails", { name: t(`settings.heroes.template.${template.id}.name`) })} onClick={() => setExpanded(open ? null : template.id)}>
                  <ChevronDown size={16} className={open ? "open" : undefined} />
                </button>
              </div>
              {open && <div className="hero-start-preview">
                <span className="global-hero-hint">{t("settings.heroes.start.previewTools")}</span>
                <div className="hero-start-tools">{template.document.allowedTools.map((tool) => <code key={tool}>{tool}</code>)}</div>
                <span className="global-hero-hint">{t("settings.heroes.start.previewPrompt")}</span>
                <pre>{t(`settings.heroes.template.${template.id}.prompt`)}</pre>
              </div>}
            </div>
          );
        })}
      </div>
    </div>
  );
}
