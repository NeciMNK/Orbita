// Localization of the web UI without a library.
//
// Data flow: I18nProvider holds the language and shares it with a translate function through
// React context, so that every component calling useI18n() follows a switch at once. The key of
// a message is its English text; ru.ts maps each key to Russian, and en.ts only replaces keys
// that are no English text. The type MessageKey makes a missing translation a compile error.
//
// Boundary: error messages of the API arrive in English and are shown as they are.
import { createContext, useContext, useEffect, useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import { en } from './en';
import { ru } from './ru';
import type { MessageKey } from './ru';

export type { MessageKey } from './ru';

export type Lang = 'ru' | 'en';

/** Returns a message with each {name} replaced by the parameter of that name. */
export type Translate = (key: MessageKey, params?: Record<string, string | number>) => string;

export interface I18n {
  lang: Lang;
  setLang: (lang: Lang) => void;
  /** BCP 47 tag for dates and numbers. */
  locale: string;
  t: Translate;
  /** Translates text from the server, such as schema titles. Unknown text stays as it is. */
  tx: (text: string) => string;
}

const STORAGE_KEY = 'orbita_lang';

const LOCALES: Record<Lang, string> = { ru: 'ru-RU', en: 'en-GB' };

// Reading and writing can throw if the browser blocks storage. The UI must work regardless.
function storedLang(): Lang {
  try {
    return window.localStorage.getItem(STORAGE_KEY) === 'en' ? 'en' : 'ru';
  } catch {
    return 'ru';
  }
}

function storeLang(lang: Lang): void {
  try {
    window.localStorage.setItem(STORAGE_KEY, lang);
  } catch {
    // The choice then lasts until the page is reloaded.
  }
}

function lookup(lang: Lang, key: string): string {
  const messages: Record<string, string | undefined> = lang === 'ru' ? ru : en;
  // hasOwn, because server text such as "constructor" must not find a member of Object.
  return (Object.hasOwn(messages, key) ? messages[key] : undefined) ?? key;
}

const I18nContext = createContext<I18n | null>(null);

export function I18nProvider({ children }: { children: ReactNode }) {
  const [lang, setLang] = useState<Lang>(storedLang);

  useEffect(() => {
    // Screen readers and the hyphenation of the browser depend on it.
    document.documentElement.lang = lang;
  }, [lang]);

  const value = useMemo<I18n>(
    () => ({
      lang,
      setLang: (next) => {
        storeLang(next);
        setLang(next);
      },
      locale: LOCALES[lang],
      t: (key, params) =>
        // One pass, so that a parameter containing "{name}" is not replaced again.
        lookup(lang, key).replace(/\{(\w+)\}/g, (match, name: string) => String(params?.[name] ?? match)),
      tx: (text) => lookup(lang, text),
    }),
    [lang],
  );
  return <I18nContext.Provider value={value}>{children}</I18nContext.Provider>;
}

/** Returns the current language and its translate function. Use it only below I18nProvider. */
export function useI18n(): I18n {
  const value = useContext(I18nContext);
  if (!value) {
    throw new Error('useI18n was called outside of I18nProvider');
  }
  return value;
}
