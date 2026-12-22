// A job's log for reading: ANSI colours to classes, the runner's
// ##[group] / ##[endgroup] markers to foldable groups, and ##[error] and
// ##[warning] lines marked. Text stays text: nothing here builds HTML.

export interface Span {
  text: string;
  cls?: string;
}
export interface Line {
  index: number;
  at: string;
  spans: Span[];
  kind?: "error" | "warning" | "command";
}
export interface Group {
  /** The ##[group] line's title, or none for lines outside a group. */
  title?: string;
  index: number;
  lines: Line[];
}

const FG: Record<number, string> = { 30: "black", 31: "red", 32: "green", 33: "yellow", 34: "blue", 35: "magenta", 36: "cyan", 37: "white" };
// eslint-disable-next-line no-control-regex
const SGR = /\x1b\[([0-9;]*)m/g;
// eslint-disable-next-line no-control-regex
const OTHER = /\x1b\[[0-9;?]*[A-Za-z]|\x1b\][^\x07]*\x07|[\x00-\x08\x0b-\x1f\x7f]/g;

/** Splits a line at SGR codes; drops every other escape. */
export function ansi(text: string): Span[] {
  const out: Span[] = [];
  let fg = "";
  let bold = false;
  let last = 0;
  const push = (t: string) => {
    t = t.replace(OTHER, "");
    if (!t) return;
    const cls = [fg && `ansi-${fg}`, bold && "ansi-bold"].filter(Boolean).join(" ");
    out.push(cls ? { text: t, cls } : { text: t });
  };
  for (const m of text.matchAll(SGR)) {
    push(text.slice(last, m.index));
    last = m.index + m[0].length;
    for (const c of (m[1] || "0").split(";").map(Number)) {
      if (c === 0) (fg = ""), (bold = false);
      else if (c === 1) bold = true;
      else if (c === 22) bold = false;
      else if (c === 39) fg = "";
      else if (FG[c]) fg = FG[c]!;
      else if (c >= 90 && c <= 97) fg = FG[c - 60]!;
    }
  }
  push(text.slice(last));
  return out;
}

// ##[group]title, or the workflow command ::group::title (::error file=x::msg).
const MARK = /^(?:##\[(group|endgroup|error|warning|command)\]|::(group|endgroup|error|warning)(?: [^:]*)?::)/;

/** Lines into groups, in order. */
export function groups(lines: { index: number; at: string; content: string }[]): Group[] {
  const out: Group[] = [];
  let cur: Group | null = null;
  for (const l of lines) {
    const m = l.content.match(MARK);
    const kind = m?.[1] ?? m?.[2];
    const rest = m ? l.content.slice(m[0].length) : l.content;
    if (kind === "group") {
      cur = { title: ansi(rest).map((s) => s.text).join(""), index: l.index, lines: [] };
      out.push(cur);
      continue;
    }
    if (kind === "endgroup") {
      cur = null;
      continue;
    }
    if (!cur) {
      const prev = out[out.length - 1];
      cur = prev && prev.title === undefined ? prev : { index: l.index, lines: [] };
      if (cur !== prev) out.push(cur);
    }
    const line: Line = { index: l.index, at: l.at, spans: ansi(rest) };
    if (kind) line.kind = kind as NonNullable<Line["kind"]>;
    cur.lines.push(line);
    if (cur.title === undefined) cur = null;
  }
  return out;
}
