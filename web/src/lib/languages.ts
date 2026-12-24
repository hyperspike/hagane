// A repo's languages as its home page shows them: the largest few by name,
// the rest as one "Other", each share as a percentage to one decimal.
import type { Language } from "@/api/types";
import { avatarColor } from "./avatar.ts";

export interface Slice {
  name: string;
  percent: number;
  color: string;
}

/** The first top languages, then Other for the rest (and for slivers under 0.1%). */
export function slices(langs: Language[], top = 6): Slice[] {
  const out: Slice[] = [];
  let other = 0;
  for (const [i, l] of langs.entries()) {
    if (i < top && l.share >= 0.001) out.push({ name: l.name, percent: l.share * 100, color: avatarColor(l.name) });
    else other += l.share;
  }
  if (other >= 0.001) out.push({ name: "Other", percent: other * 100, color: "var(--color-text-muted)" });
  return out;
}

/** 12.3%, and <0.1% for less. */
export function percent(p: number): string {
  return p < 0.1 ? "<0.1%" : `${p.toFixed(1)}%`;
}
