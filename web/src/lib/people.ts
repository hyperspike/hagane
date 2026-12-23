// The CSV that an enterprise's owners map imported people with
// (docs/design/importers.md §5): a row for each account, whose last column
// is who that is here. Read back, only the id and the person count.
import type { components } from "@/api/schema";

type S = components["schemas"];
export type Identity = S["ImportIdentity"];
export type Change = S["ImportIdentityChange"];
export type Mapping = S["ImportMapping"];

const columns = ["id", "host", "source_id", "login", "wrote", "person"];

// A spreadsheet takes a cell that starts like this for a formula, and
// logins are the source's to choose.
const cell = (v: string): string => {
  const s = /^[=+\-@\t\r]/.test(v) ? `'${v}` : v;
  return /[",\r\n]/.test(s) ? `"${s.replaceAll('"', '""')}"` : s;
};

export const toCSV = (them: Pick<Identity, "id" | "host" | "source_id" | "login" | "wrote" | "person">[]): string =>
  [columns, ...them.map((i) => [i.id, i.host, i.source_id, i.login, String(i.wrote), i.person?.login ?? ""])].map((r) => r.map(cell).join(",") + "\r\n").join("");

/** The rows of a CSV; a semicolon separates them too, as Excel's does in some countries. */
export function rows(text: string): string[][] {
  const s = text.replace(/^\uFEFF/, "");
  const first = s.slice(0, (s + "\n").search(/[\r\n]/));
  const sep = !first.includes(",") && first.includes(";") ? ";" : ",";
  const out: string[][] = [];
  let row: string[] = [];
  let v = "";
  let quoted = false;
  const end = () => {
    row.push(v);
    v = "";
    if (row.some((c) => c.trim())) out.push(row);
    row = [];
  };
  for (let i = 0; i < s.length; i++) {
    const c = s[i]!;
    if (quoted) {
      if (c !== '"') v += c;
      else if (s[i + 1] === '"') v += s[++i];
      else quoted = false;
    } else if (c === '"' && v === "") quoted = true;
    else if (c === sep) {
      row.push(v);
      v = "";
    } else if (c === "\n") end();
    else if (c !== "\r") v += c;
  }
  end();
  return out;
}

/** The changes a filled-in CSV asks for, or an error that says what is wrong with it. */
export function fromCSV(text: string): Change[] {
  const [head, ...rest] = rows(text);
  const at = (name: string) => (head ?? []).findIndex((h) => h.trim().toLowerCase() === name);
  const id = at("id");
  const person = at("person");
  if (id < 0 || person < 0) throw new Error("It needs the columns id and person. Start from the CSV that this page gives you.");
  return rest.map((r, n) => {
    const v = (r[id] ?? "").trim().toLowerCase();
    if (!/^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(v)) throw new Error(`Row ${n + 2} has no id. Leave that column as it was.`);
    return { id: v, person: (r[person] ?? "").trim().replace(/^'/, "") };
  });
}

/** Whether a checked change would change anything. */
export const changes = (m: Mapping): boolean => !!m.problem || (m.was?.login ?? "") !== (m.person?.login ?? "");

/** Many, in calls of at most n. */
export function batches<T>(all: T[], n: number): T[][] {
  const out: T[][] = [];
  for (let i = 0; i < all.length; i += n) out.push(all.slice(i, i + n));
  return out;
}
