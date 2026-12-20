"use client";

import { useT } from "@/components/LocaleProvider";
import { HeroAvatar, HERO_AVATAR_COLORS, HERO_AVATAR_ICONS, avatarColor } from "./HeroAvatar";
import type { HeroDocument } from "./hero-model";

/**
 * The identity block of the Hero form: avatar, name, description, handle.
 *
 * Extracted from HeroesSettings so that file keeps headroom in its size budget.
 * Text fields commit on blur (the caller saves); the avatar selects save on
 * change, the same way the other structured controls do.
 */
export function HeroIdentityFields({ document, isDraft, identityValid, onNameChange, onDescriptionChange, onHandleChange, onCommitText, onAvatarChange }: {
  document: HeroDocument;
  isDraft: boolean;
  /** Name and handle are both acceptable, so Create could be pressed. */
  identityValid: boolean;
  onNameChange: (value: string) => void;
  onDescriptionChange: (value: string) => void;
  onHandleChange: (value: string) => void;
  onCommitText: () => void;
  onAvatarChange: (update: { icon?: string; color?: string }) => void;
}) {
  const t = useT();
  return (
    <>
      <div className="hero-avatar-row">
        <HeroAvatar icon={document.icon} color={document.color} size={15} />
        <select value={document.icon} aria-label={t("settings.heroes.avatarIcon")} onChange={(event) => onAvatarChange({ icon: event.target.value })}>{HERO_AVATAR_ICONS.map((icon) => <option key={icon}>{icon}</option>)}</select>
        <select value={avatarColor(document.color)} aria-label={t("settings.heroes.avatarColor")} onChange={(event) => onAvatarChange({ color: event.target.value })}>{HERO_AVATAR_COLORS.map((color) => <option key={color}>{color}</option>)}</select>
      </div>
      <label>{t("settings.heroes.name")}<input value={document.name} onChange={(event) => onNameChange(event.target.value)} onBlur={onCommitText} placeholder={t("settings.heroes.namePlaceholder")} /></label>
      <label>{t("settings.heroes.description")}<input value={document.description} onChange={(event) => onDescriptionChange(event.target.value)} onBlur={onCommitText} placeholder={t("settings.heroes.descriptionPlaceholder")} /></label>
      <label>{t("settings.heroes.handle")}
        {isDraft
          ? <input value={document.handle} onChange={(event) => onHandleChange(event.target.value)} placeholder={t("settings.heroes.handlePlaceholder")} aria-describedby={identityValid ? "hero-handle-hint" : "hero-handle-hint hero-create-hint"} />
          : <input value={document.handle} disabled aria-describedby="hero-handle-hint" />}
      </label>
      <span id="hero-handle-hint" className="global-hero-hint">{t("settings.heroes.handleHint")}</span>
      {/* Explains the disabled Create button instead of leaving it dead. */}
      {isDraft && !identityValid && <span id="hero-create-hint" className="global-hero-hint is-invalid">{t("settings.heroes.createInvalid")}</span>}
    </>
  );
}
