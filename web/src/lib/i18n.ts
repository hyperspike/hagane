// The message catalogue (docs/design/everyday.md, D14): one key list,
// internal/i18n/messages/<locale>.json, which the server's emails use too.
// English is the only language. en-XA is a pseudo-locale, accented, 40%
// longer and bracketed, for seeing which text doesn't go through the
// catalogue: open any page with ?locale=en-XA (?locale=default to go back).
//
// A message is text with {name} placeholders. One with " | " in it is
// plural: two forms (one | other) or three (none | one | other), picked by
// args.count, as vue-i18n does; internal/i18n formats them the same way.
import en from "../../../internal/i18n/messages/en.json" with { type: "json" };

export type MessageKey = keyof typeof en;
export type Args = Record<string, string | number>;

export const DEFAULT = "en";
export const PSEUDO = "en-XA";

const catalogs: Record<string, Partial<Record<MessageKey, string>>> = { [DEFAULT]: en };

/** The locale to use: one asked for and stored, else the browser's first known one. */
export function pickLocale(stored: string | null, preferred: readonly string[]): string {
  if (stored === PSEUDO || (stored && stored in catalogs)) return stored;
  for (const p of preferred) {
    if (p in catalogs) return p;
    const lang = p.split("-")[0] ?? "";
    if (lang in catalogs) return lang;
  }
  return DEFAULT;
}

function stored(): string | null {
  if (typeof window === "undefined") return null;
  try {
    const asked = new URLSearchParams(window.location.search).get("locale");
    if (asked === "default") localStorage.removeItem("hagane.locale");
    else if (asked) localStorage.setItem("hagane.locale", asked);
    return localStorage.getItem("hagane.locale");
  } catch {
    return null;
  }
}

export const locale = pickLocale(stored(), typeof navigator === "undefined" ? [] : navigator.languages);
if (typeof document !== "undefined") document.documentElement.lang = locale === PSEUDO ? DEFAULT : locale;

/** key's message, in the locale, with args put in. */
export function t(key: MessageKey, args?: Args): string {
  const m = locale === PSEUDO ? pseudo(en[key]) : (catalogs[locale]?.[key] ?? en[key] ?? key);
  return format(m, args);
}

/** format puts args into a message, choosing a plural form by args.count. */
export function format(m: string, args?: Args): string {
  if (m.includes(" | ")) {
    const forms = m.split(" | ");
    const n = typeof args?.count === "number" ? args.count : 0;
    let i = forms.length - 1;
    if (forms.length === 2 && n === 1) i = 0;
    else if (forms.length >= 3 && n === 0) i = 0;
    else if (forms.length >= 3 && n === 1) i = 1;
    m = forms[i] ?? m;
  }
  return m.replace(/\{([^{}]+)\}/g, (all, name: string) => (args && name in args ? String(args[name]) : all));
}

const accents: Record<string, string> = Object.fromEntries(
  [..."abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"].map((c, i) => [c, [..."áƀçðéƒĝĥíĵķĺɱñóþǫŕšţúṽŵẋýžÁƁÇÐÉƑĜĤÍĴĶĹṀÑÓÞǪŔŠŢÚṼŴẊÝŽ"][i] ?? c]),
);

/** pseudo is a message accented, padded and bracketed, as internal/i18n's. */
export function pseudo(m: string): string {
  return m
    .split(" | ")
    .map((f) => {
      let depth = 0;
      let letters = 0;
      let out = "";
      for (const c of f) {
        if (c === "{") depth++;
        else if (c === "}") depth = Math.max(depth - 1, 0);
        else if (depth === 0 && /\p{L}/u.test(c)) {
          letters++;
          out += accents[c] ?? c;
          continue;
        }
        out += c;
      }
      return "⟦" + out + "·".repeat(Math.floor((letters * 2 + 4) / 5)) + "⟧";
    })
    .join(" | ");
}
