// Parses a unified diff body (from the first @@ on, as the API sends it)
// into rows for the diff view.

export type DiffRow =
  | { kind: "hunk"; header: string; oldStart: number; newStart: number }
  | { kind: "context" | "add" | "del"; oldLine?: number; newLine?: number; text: string }
  | { kind: "note"; text: string };

const HUNK = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@ ?(.*)$/;

export function parsePatch(patch: string): DiffRow[] {
  const rows: DiffRow[] = [];
  let oldLine = 0;
  let newLine = 0;
  const lines = patch.split("\n");
  if (lines[lines.length - 1] === "") lines.pop();
  for (const line of lines) {
    const h = HUNK.exec(line);
    if (h) {
      oldLine = Number(h[1]);
      newLine = Number(h[2]);
      rows.push({ kind: "hunk", header: line, oldStart: oldLine, newStart: newLine });
      continue;
    }
    const mark = line[0];
    const text = line.slice(1);
    if (mark === "+") rows.push({ kind: "add", newLine: newLine++, text });
    else if (mark === "-") rows.push({ kind: "del", oldLine: oldLine++, text });
    else if (mark === "\\") rows.push({ kind: "note", text: line.slice(2) });
    else rows.push({ kind: "context", oldLine: oldLine++, newLine: newLine++, text: mark === " " ? text : line });
  }
  return rows;
}
