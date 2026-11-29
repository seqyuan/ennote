"use client";

import { createContext, useCallback, useContext, useEffect, useMemo, useSyncExternalStore, type ReactNode } from "react";
import {
  applyLocaleAttribute,
  localeServerSnapshot,
  localeSnapshot,
  setStoredLocale,
  subscribeLocale,
  type Locale,
} from "@/lib/locale";
import { translate, type MessageParams, type Translator } from "@/lib/messages";

interface LocaleContextValue {
  locale: Locale;
  setLocale: (locale: Locale) => void;
}

const LocaleContext = createContext<LocaleContextValue>({ locale: "en", setLocale: () => {} });

export function LocaleProvider({ children }: { children: ReactNode }) {
  // Storage is an external store, not initial state: the export's HTML is in the
  // default locale, and a first render that read storage would hydrate a
  // different text than the markup carries.
  const locale = useSyncExternalStore(subscribeLocale, localeSnapshot, localeServerSnapshot);

  const setLocale = useCallback((next: Locale) => setStoredLocale(next), []);

  // Reflect the locale onto <html lang> (screen readers + font selection).
  useEffect(() => {
    applyLocaleAttribute(locale);
  }, [locale]);

  const value = useMemo(() => ({ locale, setLocale }), [locale, setLocale]);
  return <LocaleContext.Provider value={value}>{children}</LocaleContext.Provider>;
}

export function useLocale(): LocaleContextValue {
  return useContext(LocaleContext);
}

/** Convenience translator bound to the active locale. */
export function useT(): Translator {
  const { locale } = useLocale();
  return useCallback((key: string, params?: MessageParams) => translate(locale, key, params), [locale]);
}
