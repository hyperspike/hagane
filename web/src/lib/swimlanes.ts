// Swimlanes: a board's rows, and a roadmap's groups, by the view's
// group_by, as GitHub's "Swimlanes" and "Group by" are. Nothing here calls
// the API (boardGrid.ts does). A lane by a single select or iteration
// field is the API's: each of its cells pages on its own query, the lane's
// term and the column's together, and counts_by counts it. A lane by
// anything else (assignees, a milestone, a number) groups the cards
// loaded, as a table's groups do, and is counted once every card is.
//
// A board's cells are one list, lane by lane: cell k is lane
// floor(k / cols), column k % cols. Moving a card to another lane sets
// the lane's field too, in the same write; a lane of what the project
// can't set (the issue's assignees, labels and the like) refuses it.
import type { ProjectField, ProjectItem } from "@/api/types";
import { cellText, columnOf, inputValue, laneFields, laneQuery, lanesOf, type Column, type IssueFieldRef, type LaneSpec, type Spot } from "./projects.ts";

/** How a view's items are put in lanes. */
export type Grouping =
  /** By a single select or iteration field: the API lists and counts each lane. */
  | { kind: "field"; field: ProjectField; name: string; rows: LaneSpec[] }
  /** By anything else: the items loaded, grouped by what the column reads. */
  | { kind: "local"; column: Column; name: string };

/**
 * A view's grouping, or none: none when group_by is empty, is the title,
 * or is the board's own column field (a lane would be one column).
 */
export function groupingOf(groupBy: string | undefined, fields: ProjectField[], issueFields: IssueFieldRef[], columnField?: string): Grouping | undefined {
  if (!groupBy || groupBy === "title" || groupBy === columnField) return undefined;
  const lane = laneFields(fields).find((f) => f.id === groupBy);
  if (lane) return { kind: "field", field: lane, name: lane.name, rows: lanesOf(lane) };
  const column = columnOf(groupBy, fields, issueFields);
  if (column.kind === "unknown") return undefined;
  return { kind: "local", column, name: column.name };
}

/**
 * Why a card can't move to another lane, or "" when it can: a project
 * field is the project's to set, but an issue's assignees, labels,
 * milestone, repository and the like are the issue's.
 */
export function laneRefusal(g: Grouping | undefined): string {
  if (!g || g.kind === "field") return "";
  if (g.column.kind === "field") return "";
  return `${g.name} belongs to the issue, not the project: change it on the issue to move a card to another lane.`;
}

/** A lane of local grouping: the text its cards' column reads, "" for none. */
export interface LocalRow extends LaneSpec {
  text: string;
}

/**
 * The lanes of local grouping from the values of the cards loaded (what
 * their column reads): one a value, in the value's order (numbers as
 * numbers), and "No <name>" last, always there so a card can be moved
 * into it.
 */
export function localRows(texts: Iterable<string>, name: string): LocalRow[] {
  const seen = new Set(texts);
  seen.delete("");
  const sorted = [...seen].sort((a, b) => a.localeCompare(b, undefined, { numeric: true, sensitivity: "base" }));
  return [
    ...sorted.map((text) => ({ key: `v:${text}`, name: text, q: "", value: text, text })),
    { key: "none", name: `No ${name}`, q: "", value: null, text: "" },
  ];
}

/** The lane of local grouping an item is in. */
export const localRowOf = (rows: LocalRow[], it: ProjectItem, column: Column) => {
  const t = cellText(it, column);
  const k = rows.findIndex((r) => r.text === t);
  return k >= 0 ? k : rows.length - 1;
};

/** A cell's spec: the column's value, asked for with the lane's term and the column's. */
export function cellSpec(row: LaneSpec, col: LaneSpec): LaneSpec {
  return { ...col, key: `${row.key}|${col.key}`, name: row.name ? `${col.name} in ${row.name}` : col.name, q: laneQuery(row.q, col.q) };
}

/** Every cell of a board, lane by lane. */
export const cellSpecs = (rows: LaneSpec[], cols: LaneSpec[]) => rows.flatMap((r) => cols.map((c) => cellSpec(r, c)));

/** Cell k's lane and column. */
export const cellAt = (k: number, cols: number) => ({ row: Math.floor(k / Math.max(cols, 1)), col: k % Math.max(cols, 1) });

/** The cell of a lane and a column. */
export const cellIndex = (row: number, col: number, cols: number) => row * cols + col;

/**
 * The spot an arrow key moves a held card to on a board of lanes: left
 * and right go across the columns of its lane; up from a cell's top and
 * down from its end go to the same column of the next lane that is open
 * (a folded lane is passed over). sizes are the cells' lengths without
 * the held card.
 */
export function gridStep(spot: Spot, key: string, sizes: number[], cols: number, open: (row: number) => boolean): Spot {
  const rows = Math.ceil(sizes.length / Math.max(cols, 1));
  const { row, col } = cellAt(spot.lane, cols);
  const size = (k: number) => sizes[k] ?? 0;
  const at = (r: number, c: number, index: number) => {
    const k = cellIndex(r, c, cols);
    return { lane: k, index: Math.min(Math.max(index, 0), size(k)) };
  };
  if (key === "ArrowLeft") return col > 0 ? at(row, col - 1, spot.index) : spot;
  if (key === "ArrowRight") return col < cols - 1 ? at(row, col + 1, spot.index) : spot;
  if (key === "ArrowUp") {
    if (spot.index > 0) return { lane: spot.lane, index: spot.index - 1 };
    for (let r = row - 1; r >= 0; r--) if (open(r)) return at(r, col, size(cellIndex(r, col, cols)));
    return spot;
  }
  if (key === "ArrowDown") {
    if (spot.index < size(spot.lane)) return { lane: spot.lane, index: spot.index + 1 };
    for (let r = row + 1; r < rows; r++) if (open(r)) return at(r, col, 0);
    return spot;
  }
  if (key === "Home") return { lane: spot.lane, index: 0 };
  if (key === "End") return { lane: spot.lane, index: size(spot.lane) };
  return spot;
}

/** What moving a card into a lane sets, besides its column: the lane's value, or none when the lane's isn't the project's to set. */
export function laneSet(g: Grouping | undefined, row: LaneSpec): { field: string; value: unknown } | undefined {
  if (!g) return undefined;
  if (g.kind === "field") return { field: g.field.id, value: row.value };
  if (g.column.kind !== "field") return undefined;
  return { field: g.column.field.id, value: row.value === null ? null : inputValue(g.column.field.data_type, row.value) };
}

/**
 * A card as it reads in its new lane of local grouping, before the API
 * answers: the lane field's value set to the lane's. Cells of a field the
 * API lists need nothing: the card is moved between their lists.
 */
export function relabelled(it: ProjectItem, g: Grouping | undefined, row: LaneSpec): ProjectItem {
  if (!g || g.kind !== "local" || g.column.kind !== "field") return it;
  const f = g.column.field;
  const rest = it.fields.filter((v) => v.field_id !== f.id);
  if (row.value === null) return { ...it, fields: rest };
  return { ...it, fields: [...rest, { field_id: f.id, name: f.name, data_type: f.data_type, value: inputValue(f.data_type, row.value) }] as ProjectItem["fields"] };
}

/** A move's write with the lane's value put in: one write, the column's value and the lane's together. */
export function withLane<B extends { fields?: { field: string; value: string | null }[] }>(body: B | null, set: { field: string; value: unknown } | undefined): B | null {
  if (!set) return body;
  const out = { ...(body ?? {}) } as B;
  out.fields = [...(body?.fields ?? []).filter((f) => f.field !== set.field), set as { field: string; value: string | null }];
  return out;
}

/**
 * Where a card goes in its column's list, as loaded, when it lands at
 * index of a cell of local grouping: after the cell's card above it, else
 * before the cell's first, else at the column's end. cell and column are
 * without the card.
 */
export function columnIndex(column: { id: string }[], cell: { id: string }[], index: number): number {
  if (index > 0 && cell[index - 1]) return column.findIndex((x) => x.id === cell[index - 1]!.id) + 1;
  if (cell[0]) return Math.max(0, column.findIndex((x) => x.id === cell[0]!.id));
  return column.length;
}
