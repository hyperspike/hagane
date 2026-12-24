// CSV and TSV files, shown as a table (RFC 4180: quoted fields may hold the
// separator, line breaks and "" for a quote). Lenient as GitHub's is: rows
// may differ in length, and a stray quote inside an unquoted field is text.

/** Files shown as a table: .csv by commas, .tsv by tabs. */
export function separatorOf(path: string): string | undefined {
  if (/\.csv$/i.test(path)) return ",";
  if (/\.tsv$/i.test(path)) return "\t";
  return undefined;
}

export interface Table {
  rows: string[][];
  /** The widest row's length. */
  width: number;
  /** Rows past max weren't parsed. */
  more: boolean;
  /** A quoted field was still open at the end: the file isn't CSV after all. */
  unclosed: boolean;
}

/** Up to max rows of text; a final line break ends the last row, not a new one. */
export function parseTable(text: string, sep: string, max = 1000): Table {
  const rows: string[][] = [];
  let row: string[] = [];
  let field = "";
  let quoted = false;
  let start = true; // at a field's first character
  let i = text.charCodeAt(0) === 0xfeff ? 1 : 0;
  const endRow = () => {
    row.push(field);
    rows.push(row);
    row = [];
    field = "";
    start = true;
  };
  for (; i < text.length; i++) {
    const c = text[i];
    if (quoted) {
      if (c === '"') {
        if (text[i + 1] === '"') {
          field += '"';
          i++;
        } else quoted = false;
      } else field += c;
      continue;
    }
    if (c === '"' && start) {
      quoted = true;
      start = false;
    } else if (c === sep) {
      row.push(field);
      field = "";
      start = true;
    } else if (c === "\n" || c === "\r") {
      if (c === "\r" && text[i + 1] === "\n") i++;
      endRow();
      if (rows.length === max) {
        i++;
        break;
      }
    } else {
      field += c;
      start = false;
    }
  }
  const more = i < text.length;
  const unclosed = quoted;
  if (!more && (field !== "" || row.length > 0 || !start)) endRow();
  return { rows, width: rows.reduce((w, r) => Math.max(w, r.length), 0), more, unclosed };
}
