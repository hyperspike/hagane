// Checking a workflow while it's edited: which files are workflows, and
// where a problem's line and column are in the text.

/** A file Hagane reads as a workflow: *.yml or *.yaml directly in .forgejo/workflows, .gitea/workflows or .github/workflows. */
export const isWorkflowPath = (p: string) => /^\.(forgejo|gitea|github)\/workflows\/[^/]+\.ya?ml$/.test(p.trim());

/** The offset in text of a 1-based line and column (in characters), clamped to the line. */
export function offsetOf(text: string, line: number, column: number): number {
  if (line < 1) return 0;
  let at = 0;
  for (let l = 1; l < line; l++) {
    const nl = text.indexOf("\n", at);
    if (nl < 0) return text.length;
    at = nl + 1;
  }
  const nl = text.indexOf("\n", at);
  const end = nl < 0 ? text.length : nl;
  let i = at;
  for (let c = 1; c < column && i < end; c++) i += text.codePointAt(i)! > 0xffff ? 2 : 1;
  return i;
}

/** "Line 3, column 5", or "The file" for the whole of it. */
export const where = (p: { line: number; column: number }) => (p.line > 0 ? `Line ${p.line}, column ${p.column}` : "The file");

/** "2 errors, 1 warning", or "" for none. */
export function tally(ps: { severity: string }[]): string {
  const e = ps.filter((p) => p.severity === "error").length;
  const w = ps.length - e;
  const n = (k: number, one: string) => (k === 1 ? `1 ${one}` : `${k} ${one}s`);
  return [e ? n(e, "error") : "", w ? n(w, "warning") : ""].filter(Boolean).join(", ");
}
