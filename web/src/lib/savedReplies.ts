// Saved replies: picking one by what's typed.
import type { components } from "@/api/schema";

export type SavedReply = components["schemas"]["SavedReply"];

/** The replies whose title or text has every word of q, case ignored. */
export function matching(all: SavedReply[], q: string): SavedReply[] {
  const words = q.toLowerCase().split(/\s+/).filter(Boolean);
  return all.filter((r) => {
    const hay = `${r.title}\n${r.body}`.toLowerCase();
    return words.every((w) => hay.includes(w));
  });
}
