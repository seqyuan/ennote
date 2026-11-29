export type Locale = "en" | "zh-CN";

export const LOCALES: readonly Locale[] = ["en", "zh-CN"];

const STORAGE_KEY = "ennote-locale";

/** Read the persisted locale ("en" fallback; fixed default, not browser-derived). */
export function readLocale(): Locale {
  if (typeof window === "undefined") return "en";
  try {
    const stored = window.localStorage.getItem(STORAGE_KEY);
    if (stored === "en" || stored === "zh-CN") return stored;
  } catch { /* unavailable storage: fall through to the default */ }
  return "en";
}

/** Persist the active locale. */
export function writeLocale(locale: Locale): void {
  try {
    window.localStorage.setItem(STORAGE_KEY, locale);
  } catch { /* unavailable storage: preference is best-effort */ }
}

/** Reflect the locale onto the document element (screen readers + font selection). */
export function applyLocaleAttribute(locale: Locale): void {
  if (typeof document !== "undefined") document.documentElement.lang = locale;
}

/**
 * The locale as an external store.
 *
 * A static export renders its HTML in the default locale while the browser holds
 * the stored one, so reading storage during the first render hydrates text the
 * markup does not carry (React #418). `useSyncExternalStore` takes the server
 * snapshot from the export and the client snapshot from storage, which is the
 * one way to read a preference without either a hydration mismatch or a
 * setState-in-effect cascade.
 */
const listeners = new Set<() => void>();

export function subscribeLocale(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function localeSnapshot(): Locale {
  return readLocale();
}

export function localeServerSnapshot(): Locale {
  return "en";
}

/** Persist the preference and tell the provider, which is the only subscriber. */
export function setStoredLocale(locale: Locale): void {
  writeLocale(locale);
  for (const listener of listeners) listener();
}
