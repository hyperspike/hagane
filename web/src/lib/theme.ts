// The theme and colour-vision preference, kept in localStorage: it is this
// browser's, not the account's. Applied as data-theme, data-brand and
// data-cvd on <html>, which tokens.css keys on. data-theme is always the
// mode (auto, light or dark), so code that asks whether it is dark needn't
// know the brands; a brand's palette is data-brand.
import { ref, watch } from "vue";
import { t } from "./i18n.ts";
import { THEMES, split, type Theme } from "./palette.ts";

export { THEMES, split, type Theme };

export const CVDS = ["none", "deuteranopia-protanopia", "tritanopia"] as const;
export type Cvd = (typeof CVDS)[number];
export const CVD_LABELS: Record<Cvd, string> = {
  none: t("app.cvd.none"),
  "deuteranopia-protanopia": t("app.cvd.deuteranopia-protanopia"),
  tritanopia: t("app.cvd.tritanopia"),
};

function read<T extends string>(key: string, allowed: readonly T[], fallback: T): T {
  try {
    const v = localStorage.getItem(key);
    return allowed.includes(v as T) ? (v as T) : fallback;
  } catch {
    return fallback;
  }
}

export const theme = ref<Theme>(read("hagane.theme", THEMES, "auto"));
export const cvd = ref<Cvd>(read("hagane.cvd", CVDS, "none"));

function apply() {
  const el = document.documentElement;
  const { mode, brand } = split(theme.value);
  el.dataset.theme = mode;
  if (brand) el.dataset.brand = brand;
  else delete el.dataset.brand;
  if (cvd.value === "none") delete el.dataset.cvd;
  else el.dataset.cvd = cvd.value;
  try {
    localStorage.setItem("hagane.theme", theme.value);
    localStorage.setItem("hagane.cvd", cvd.value);
  } catch {
    // Storage can be off; the choice then lasts for this page only.
  }
}

watch([theme, cvd], apply, { immediate: true });
