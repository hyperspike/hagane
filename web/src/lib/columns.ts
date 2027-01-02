// A board's columns, edited on the board: the options of its select field
// (GitHub's order is the options' order), and the view's own limits and
// hidden columns. Every change to the options is one updateProjectField
// with the whole list, which drops any option left out and its values:
// so every kept option goes with its id, and a rename never deletes.
import type { IssueFieldOption, IssueFieldOptionInput, IssueTypeColor, ProjectColumnLimit, ProjectField } from "@/api/types";
import { laneFields, type LaneSpec } from "./projects.ts";

/** The field a board's columns are of: the view's column field, else Status, else the first select or iteration field (the server's rule too). */
export function boardFieldOf(fields: ProjectField[], columnField: string | undefined): ProjectField | undefined {
  const fs = laneFields(fields);
  return fs.find((f) => f.id === columnField) ?? fs.find((f) => f.name.toLowerCase() === "status") ?? fs[0];
}

/** The column of the items without a value, in limits and hidden columns. */
export const NONE = "none";

/** A lane's key as limits and hidden columns name it: an option's or iteration's id, or none. */
export const columnKey = (lane: Pick<LaneSpec, "value">): string => lane.value ?? NONE;

/** The options as the API takes them back, each with its id so it and its values stay. */
export const inputsOf = (options: IssueFieldOption[]): IssueFieldOptionInput[] =>
  options.map((o) => ({ id: o.id, name: o.name, color: o.color, description: o.description }));

/** The options with a new one at the end. */
export function withOption(options: IssueFieldOption[], o: { name: string; color: IssueTypeColor; description?: string }): IssueFieldOptionInput[] {
  return [...inputsOf(options), { name: o.name.trim(), color: o.color, description: o.description ?? "" }];
}

/** The options with one changed: renamed, recoloured or described. Its id stays. */
export function withChange(options: IssueFieldOption[], id: string, change: Partial<Pick<IssueFieldOption, "name" | "color" | "description">>): IssueFieldOptionInput[] {
  return inputsOf(options).map((o) => (o.id === id ? { ...o, ...change, ...(change.name !== undefined ? { name: change.name.trim() } : {}) } : o));
}

/** The options without one: it goes, and its values with it. */
export const withoutOption = (options: IssueFieldOption[], id: string): IssueFieldOptionInput[] => inputsOf(options).filter((o) => o.id !== id);

/** The options with the one at from moved to index to (clamped). */
export function reordered(options: IssueFieldOption[], from: number, to: number): IssueFieldOptionInput[] {
  const list = inputsOf(options);
  if (from < 0 || from >= list.length) return list;
  const [o] = list.splice(from, 1);
  list.splice(Math.min(Math.max(to, 0), list.length), 0, o!);
  return list;
}

/**
 * One change to a board's columns, by option id, so it can be made again on
 * a list read afresh when another's change came first (updateProjectField
 * answers 409 field_changed to a list read before it).
 */
export type ColumnEdit =
  | { kind: "add"; name: string; color: IssueTypeColor }
  | { kind: "change"; id: string; name: string; color: IssueTypeColor; description: string }
  | { kind: "remove"; id: string }
  | { kind: "shift"; id: string; by: -1 | 1 }
  | { kind: "move"; id: string; to: string };

/** The options with the edit made, or null when it no longer fits them: the column is gone, or a name now clashes. */
export function applyEdit(options: IssueFieldOption[], e: ColumnEdit): IssueFieldOptionInput[] | null {
  const at = (id: string) => options.findIndex((o) => o.id === id);
  switch (e.kind) {
    case "add":
      return nameTaken(options, e.name) || options.length >= 50 ? null : withOption(options, e);
    case "change":
      return at(e.id) < 0 || nameTaken(options, e.name, e.id) ? null : withChange(options, e.id, e);
    case "remove":
      return at(e.id) < 0 ? null : withoutOption(options, e.id);
    case "shift":
      return at(e.id) < 0 ? null : reordered(options, at(e.id), at(e.id) + e.by);
    case "move":
      // To where the column dropped on is: it must still be there.
      return at(e.id) < 0 || at(e.to) < 0 ? null : reordered(options, at(e.id), at(e.to));
  }
}

/** Whether a name would clash with another option's (the API refuses it), case aside. */
export const nameTaken = (options: IssueFieldOption[], name: string, except?: string) =>
  options.some((o) => o.id !== except && o.name.toLowerCase() === name.trim().toLowerCase());

/** A column's limit in a view, if it has one. */
export const limitOf = (limits: ProjectColumnLimit[], key: string): number | undefined => limits.find((l) => l.option_id === key)?.limit;

/** Whether a column's limit is hard: the server refuses an item beyond it. */
export const hardOf = (limits: ProjectColumnLimit[], key: string): boolean => limits.find((l) => l.option_id === key)?.hard === true;

/** The view's limits with one column's set (hard, or soft), or taken off with null (or anything below 1). */
export function withLimit(limits: ProjectColumnLimit[], key: string, limit: number | null, hard = false): ProjectColumnLimit[] {
  const rest = limits.filter((l) => l.option_id !== key);
  return limit !== null && Number.isInteger(limit) && limit >= 1 ? [...rest, { option_id: key, limit, ...(hard ? { hard } : {}) }] : rest;
}

/**
 * Why a column refuses one more item, or undefined when it takes it: a hard
 * limit it is at or past. total is what the reader counts, which is never
 * more than the server's count (it counts items the reader can't read
 * too), so a column said to be full is full; one said not to be may still
 * be, and the server says so.
 */
export function fullReason(name: string, total: number, limit: number | undefined, hard: boolean): string | undefined {
  if (!hard || !limit || total < limit) return undefined;
  return `${name} is full: its limit of ${limit} is hard, so it takes no more items.`;
}

/** The view's hidden columns with one hidden or shown. */
export function withHidden(hidden: string[], key: string, hide: boolean): string[] {
  const rest = hidden.filter((h) => h !== key);
  return hide ? [...rest, key] : rest;
}

/** The lanes a view shows: those it doesn't hide. */
export const shownLanes = <T extends Pick<LaneSpec, "value">>(lanes: T[], hidden: string[]) => lanes.filter((l) => !hidden.includes(columnKey(l)));

/** The lanes a view hides, to show again. */
export const hiddenLanes = <T extends Pick<LaneSpec, "value">>(lanes: T[], hidden: string[]) => lanes.filter((l) => hidden.includes(columnKey(l)));

/**
 * How a column's count reads against its limit: "5 / 4", over when past it.
 * A soft limit warns; a hard one is full at it, and refuses more.
 */
export function countLabel(total: number, limit: number | undefined, hard = false): { text: string; over: boolean; full: boolean; label: string } {
  if (!limit) return { text: String(total), over: false, full: false, label: `${total} items` };
  const over = total > limit;
  const full = hard && total >= limit;
  const said = full ? ", full: it takes no more" : over ? ", over the limit" : "";
  return { text: `${total} / ${limit}`, over, full, label: `${total} items, ${hard ? "hard " : ""}limit ${limit}${said}` };
}

/** Whether a field's columns are edited on the board (a select's), or in its iteration settings. */
export const editsOptions = (f: ProjectField | undefined) => f?.data_type === "single_select";

/** A column's place in the options, from its lane among the lanes shown (some hidden). */
export function optionAt(options: IssueFieldOption[], lanes: Pick<LaneSpec, "value">[], laneIndex: number): number {
  for (let k = laneIndex; k < lanes.length; k++) {
    const i = options.findIndex((o) => o.id === lanes[k]!.value);
    if (i >= 0) return i;
  }
  return options.length;
}
