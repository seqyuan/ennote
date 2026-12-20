"use client";

import { Moon, Sun } from "lucide-react";
import { useTheme } from "@/hooks/useTheme";
import { useT } from "@/components/LocaleProvider";
import { IconButton } from "@/components/ui";

/**
 * Single-button theme toggle (annodex style): clicking switches between light
 * and dark with the circular wipe transition. No "system" picker — the first
 * visit still follows the OS preference until the user chooses explicitly.
 */
export function ThemeControl() {
  const { isDark, toggleTheme } = useTheme();
  const t = useT();
  return (
    <IconButton
      label={isDark ? t("topbar.switchToLight") : t("topbar.switchToDark")}
      title={isDark ? t("topbar.switchToLight") : t("topbar.switchToDark")}
      aria-pressed={isDark}
      onClick={(event) => {
        const rect = event.currentTarget.getBoundingClientRect();
        toggleTheme({ x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 });
      }}
    >
      {isDark ? <Sun size={15} aria-hidden="true" /> : <Moon size={15} aria-hidden="true" />}
    </IconButton>
  );
}
