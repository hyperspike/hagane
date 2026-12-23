// Completion for @people and #issues in a Markdown field: what is being
// typed at the caret, and the text once something is picked.

export interface Trigger {
  kind: "@" | "#";
  term: string;
  /** Where the @ or # is. */
  start: number;
}

/** The @name or #words that ends at the caret; undefined inside code or a word. */
export function trigger(text: string, caret: number): Trigger | undefined {
  const line = text.slice(text.lastIndexOf("\n", caret - 1) + 1, caret);
  const m = /(?:^|[\s([{,;:"'*_~>])([@#])([\w./-]{0,60})$/.exec(line);
  if (!m) return undefined;
  if ((line.slice(0, m.index).split("`").length - 1) % 2) return undefined;
  if ((text.slice(0, caret).match(/^ {0,3}(```|~~~)/gm)?.length ?? 0) % 2) return undefined;
  const term = m[2]!;
  return { kind: m[1] as "@" | "#", term, start: caret - term.length - 1 };
}

/** text with what was being typed replaced by pick and a space, and where the caret goes. */
export function complete(text: string, caret: number, t: Trigger, pick: string): { text: string; caret: number } {
  const rest = text.slice(caret);
  const head = `${text.slice(0, t.start)}${t.kind}${pick}${/^\s/.test(rest) ? "" : " "}`;
  return { text: head + rest, caret: head.length + (/^\s/.test(rest) ? 1 : 0) };
}
