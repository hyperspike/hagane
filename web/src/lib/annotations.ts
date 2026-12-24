// A commit's check annotations at the lines of its diff: each under the
// last line of its range that the diff shows on the head's side, or, when
// it shows none, among those elsewhere.
import type { components } from "@/api/schema";
import { parsePatch } from "./diff.ts";

export type LineAnnotation = components["schemas"]["CommitCheckAnnotation"];

/** The head-side lines a patch shows: added and context lines. */
export function headLines(patch: string | undefined): Set<number> {
  const out = new Set<number>();
  for (const r of patch ? parsePatch(patch) : []) {
    if ((r.kind === "add" || r.kind === "context") && r.newLine) out.add(r.newLine);
  }
  return out;
}

export interface Placed {
  /** By path, then the line it goes under. */
  at: Map<string, Map<number, LineAnnotation[]>>;
  /** On files of the diff, at lines it doesn't show; and, once every file is loaded, on files it hasn't. */
  elsewhere: LineAnnotation[];
}

export function place(items: readonly LineAnnotation[], files: readonly { path: string; patch?: string }[], complete: boolean): Placed {
  const lines = new Map(files.map((f) => [f.path, headLines(f.patch)]));
  const out: Placed = { at: new Map(), elsewhere: [] };
  for (const a of items) {
    const shown = lines.get(a.path);
    if (!shown) {
      if (complete) out.elsewhere.push(a);
      continue;
    }
    let line = 0;
    for (let n = Math.max(a.end_line, a.start_line); n >= a.start_line; n--) {
      if (shown.has(n)) {
        line = n;
        break;
      }
    }
    if (!line) {
      out.elsewhere.push(a);
      continue;
    }
    if (!out.at.has(a.path)) out.at.set(a.path, new Map());
    const m = out.at.get(a.path)!;
    m.set(line, [...(m.get(line) ?? []), a]);
  }
  return out;
}
