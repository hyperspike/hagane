// Git's conflict markers in a file: finding each conflict and resolving it
// by taking one side, the other, or both. Head's side comes first.
//
//   <<<<<<< head
//   ...head's lines
//   ||||||| base       (only with diff3: the common ancestor, dropped)
//   =======
//   ...base's lines
//   >>>>>>> base

export interface Conflict {
  /** The 0-based line of its "<<<<<<<" and its ">>>>>>>". */
  start: number;
  end: number;
  head: string[];
  base: string[];
  headLabel: string;
  baseLabel: string;
}
export type Side = "head" | "base" | "both";

const open = (l: string) => l.startsWith("<<<<<<<");
const ancestor = (l: string) => l.startsWith("|||||||");
const middle = (l: string) => l === "=======" || l === "=======\r";
const close = (l: string) => l.startsWith(">>>>>>>");
const label = (l: string) => l.slice(7).trim();

export function conflicts(text: string): Conflict[] {
  const lines = text.split("\n");
  const out: Conflict[] = [];
  for (let i = 0; i < lines.length; i++) {
    if (!open(lines[i]!)) continue;
    const c: Conflict = { start: i, end: -1, head: [], base: [], headLabel: label(lines[i]!), baseLabel: "" };
    let part: "head" | "ancestor" | "base" = "head";
    let j = i + 1;
    for (; j < lines.length; j++) {
      const l = lines[j]!;
      if (part === "head" && ancestor(l)) part = "ancestor";
      else if (part !== "base" && middle(l)) part = "base";
      else if (part === "base" && close(l)) break;
      else if (part === "head") c.head.push(l);
      else if (part === "base") c.base.push(l);
    }
    if (j >= lines.length) break; // unterminated: not a conflict we can resolve
    c.end = j;
    c.baseLabel = label(lines[j]!);
    out.push(c);
    i = j;
  }
  return out;
}

/** The text with conflict n replaced by the chosen side's lines. */
export function resolve(text: string, n: number, side: Side): string {
  const c = conflicts(text)[n];
  if (!c) return text;
  const lines = text.split("\n");
  const keep = side === "head" ? c.head : side === "base" ? c.base : [...c.head, ...c.base];
  lines.splice(c.start, c.end - c.start + 1, ...keep);
  return lines.join("\n");
}

/** Whether a marker line is left anywhere: the server refuses such a file. */
export function hasMarkers(text: string): boolean {
  return text.split("\n").some((l) => open(l) || close(l) || middle(l) || ancestor(l));
}
