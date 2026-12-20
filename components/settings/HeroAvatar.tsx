"use client";

import { BarChart3, BookOpen, Bot, FlaskConical, PenLine, Search, ShieldCheck, type LucideIcon } from "lucide-react";

// A Hero's icon and colour are two plain strings in its document ("bot" and
// "neutral" by default). The set below is what the picker can render: an
// unknown name falls back to the bot rather than showing nothing, so a document
// written by hand or by an older version still draws.
const ICONS: Record<string, LucideIcon> = {
  bot: Bot, shield: ShieldCheck, search: Search, pen: PenLine,
  chart: BarChart3, book: BookOpen, flask: FlaskConical,
};

// Colour names are the tokens the theme already has, so a Hero's accent follows
// light/dark like everything else instead of freezing a hex value in a file.
export const HERO_AVATAR_ICONS = Object.keys(ICONS);
export const HERO_AVATAR_COLORS = ["neutral", "accent", "info", "success", "warning", "danger"] as const;

export function avatarColor(color: string): string {
  return (HERO_AVATAR_COLORS as readonly string[]).includes(color) ? color : "neutral";
}

export function HeroAvatar({ icon, color, size = 16 }: { icon: string; color: string; size?: number }) {
  const Glyph = ICONS[icon] ?? Bot;
  return <span className={`hero-avatar is-${avatarColor(color)}`} aria-hidden="true"><Glyph size={size} /></span>;
}
