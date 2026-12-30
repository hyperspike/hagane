// The themes one can pick, and what each sets on <html>: a mode (auto,
// light or dark, as data-theme) and, for a brand's, its palette (as
// data-brand). Kept apart from theme.ts, which touches the document, so
// tests can import it.
export const THEMES = ["auto", "light", "dark", "hyperspike", "hyperspike-light", "hyperspike-dark"] as const;
export type Theme = (typeof THEMES)[number];
export type Mode = "auto" | "light" | "dark";

/** A theme's mode and brand: hyperspike-dark is dark, in Hyperspike's palette; hyperspike follows the system. */
export function split(th: Theme): { mode: Mode; brand?: string } {
  if (th === "auto" || th === "light" || th === "dark") return { mode: th };
  const [brand = th, mode = "auto"] = th.split("-");
  return { mode: mode as Mode, brand };
}
