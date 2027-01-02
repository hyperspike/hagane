// A board's cards in cells: its columns, and when the view has swimlanes
// (group_by), its lanes across them. To the mover it is lanes like any
// other, one a cell, lane by lane (swimlanes.ts's cellAt).
//
// Without swimlanes a cell is a column: it pages on its own query and one
// counts_by call counts them all, as before. With lanes by a single
// select or iteration field, each cell pages on its own query (the lane's
// term and the column's) and counts itself on its first page; one
// counts_by call by the column field counts each column across every
// lane (what a column's limit is of), and one by the lane field counts
// each lane. With lanes by anything else, the columns page as without
// lanes and the cards loaded are put in lanes by what they read, as a
// table's groups are; those lanes are counted once every card is loaded.
import { computed, reactive, watch } from "vue";
import type { ProjectField, ProjectItem } from "@/api/types";
import { useLanes, type Lane, type Lanes } from "./lanes";
import { listItems, type ProjectAt } from "./projectCalls";
import { ALL_LANE, cellText, countFor, valueOf, type LaneSpec } from "./projects";
import { cellAt, cellIndex, cellSpec, cellSpecs, columnIndex, localRowOf, localRows, relabelled, type Grouping, type LocalRow } from "./swimlanes";

export interface GridSource {
  at: ProjectAt;
  view?: number | undefined;
  q: string;
  archived?: boolean | undefined;
  /** The columns shown. */
  columns: LaneSpec[];
  /** The field the columns are of. */
  field: ProjectField;
  /** The view's swimlanes, if it has them. */
  grouping?: Grouping | undefined;
}

export interface GridRow extends LaneSpec {
  /** Its cards, or null while that isn't known (lanes of the cards loaded, with more to load). */
  total: number | null;
}

export interface BoardGrid extends Lanes {
  /** The lanes, top to bottom: one, without a name, when the view has none. */
  rows: GridRow[];
  cols: number;
  grouped: boolean;
  /** Column c's cards across every lane: what its limit is of. */
  columnTotal: (c: number) => number;
  /** Cell k's cards, or null while that isn't known. */
  cellTotal: (k: number) => number | null;
  /** Column c, when it pages as one (lanes of the cards loaded) and has more. */
  columnMore: (c: number) => Lane | undefined;
  /** What a card now in cell k goes after in the view's order: the card above it, or none. */
  afterIn: (k: number, id: string) => string | null;
  /** The cell a card belongs in, by its values. */
  cellOf: (it: ProjectItem) => number;
}

// A board with lanes asks for every cell: fewer at a time.
const CELL_LIMIT = 20;

export function useBoardGrid(source: () => GridSource | undefined): BoardGrid {
  const grouping = () => source()?.grouping;
  const base = useLanes(() => {
    const s = source();
    if (!s) return undefined;
    const common = { at: s.at, view: s.view, q: s.q, archived: s.archived };
    const g = s.grouping;
    if (g?.kind === "field") return { ...common, specs: cellSpecs(g.rows, s.columns), limit: CELL_LIMIT };
    return { ...common, specs: s.columns, countsBy: s.field.id };
  });
  const cols = () => source()?.columns.length ?? 0;

  // Lanes by a field: each column's count and each lane's, in two calls.
  const totals = reactive({ cols: [] as number[], rows: [] as number[] });
  let seq = 0;
  async function count() {
    const s = source();
    const mine = ++seq;
    totals.cols = [];
    totals.rows = [];
    const g = s?.grouping;
    if (!s || g?.kind !== "field") return;
    const ask = (by: string) => listItems(s.at, { view: s.view, q: s.q, archived: s.archived, limit: 1, countsBy: by });
    try {
      const [c, r] = await Promise.all([ask(s.field.id), ask(g.field.id)]);
      if (mine !== seq) return;
      totals.cols = s.columns.map((l) => countFor(c.counts ?? [], l));
      totals.rows = g.rows.map((l) => countFor(r.counts ?? [], l));
    } catch {
      // The cells' own queries say what went wrong.
    }
  }
  watch(
    () => JSON.stringify(source() ?? null),
    () => void count(),
    { immediate: true },
  );

  // Lanes of the cards loaded. A lane stays until the board is read again,
  // so that moving a lane's last card out doesn't renumber the lanes under
  // a move being written.
  let seenFor = "";
  let seen = new Set<string>();
  const local = computed(() => {
    const s = source();
    const g = s?.grouping;
    if (!s || g?.kind !== "local") return undefined;
    const key = JSON.stringify(s);
    if (key !== seenFor) {
      seenFor = key;
      seen = new Set();
    }
    for (const l of base.lanes) for (const it of l.items) seen.add(cellText(it, g.column));
    const rows = localRows(seen, g.name);
    const more = base.lanes.some((l) => l.next || l.loading);
    const cells: Lane[] = [];
    const counts = rows.map(() => 0);
    rows.forEach((r, ri) =>
      base.lanes.forEach((col) => {
        const items = col.items.filter((it) => localRowOf(rows, it, g.column) === ri);
        counts[ri]! += items.length;
        cells.push({ ...cellSpec(r, col), items, total: items.length, next: undefined, loading: col.loading, error: ri === 0 ? col.error : undefined });
      }),
    );
    return { rows, cells, more, counts };
  });

  const adjust = (from: number | undefined, to: number | undefined) => {
    const n = cols();
    if (grouping()?.kind !== "field" || !n) return;
    if (from !== undefined) {
      const a = cellAt(from, n);
      if (totals.cols[a.col] !== undefined) totals.cols[a.col] = Math.max(0, totals.cols[a.col]! - 1);
      if (totals.rows[a.row] !== undefined) totals.rows[a.row] = Math.max(0, totals.rows[a.row]! - 1);
    }
    if (to !== undefined) {
      const b = cellAt(to, n);
      if (totals.cols[b.col] !== undefined) totals.cols[b.col]! += 1;
      if (totals.rows[b.row] !== undefined) totals.rows[b.row]! += 1;
    }
  };

  function rowOfItem(it: ProjectItem): number {
    const g = grouping();
    if (!g) return 0;
    if (g.kind === "local") return local.value ? localRowOf(local.value.rows, it, g.column) : 0;
    const v = valueOf(it, g.field.id);
    const id = v?.single_select_option?.id ?? v?.iteration?.id ?? null;
    return Math.max(0, g.rows.findIndex((r) => r.value === id));
  }
  function colOfItem(it: ProjectItem): number {
    const s = source();
    if (!s) return 0;
    const v = valueOf(it, s.field.id);
    const id = v?.single_select_option?.id ?? v?.iteration?.id ?? null;
    return Math.max(0, s.columns.findIndex((c) => c.value === id));
  }

  const grid = reactive({
    get lanes() {
      return local.value?.cells ?? base.lanes;
    },
    get rows(): GridRow[] {
      const g = grouping();
      if (!g) return [{ ...ALL_LANE, total: null }];
      if (g.kind === "field") return g.rows.map((r, k) => ({ ...r, total: totals.rows[k] ?? null }));
      const l = local.value;
      return (l?.rows ?? []).map((r: LocalRow, k) => ({ ...r, total: l?.more ? null : (l?.counts[k] ?? 0) }));
    },
    get cols() {
      return cols();
    },
    get grouped() {
      return !!grouping();
    },
    async reload() {
      await Promise.all([base.reload(), count()]);
    },
    more: (lane: Lane) => base.more(lane),
    replace: (it: ProjectItem) => base.replace(it),
    move(it: ProjectItem, from: number, to: number, index: number) {
      const g = grouping();
      const l = local.value;
      if (g?.kind === "local" && l) {
        const n = cols();
        const a = cellAt(from, n);
        const b = cellAt(to, n);
        const cell = (l.cells[to]?.items ?? []).filter((x) => x.id !== it.id);
        const column = (base.lanes[b.col]?.items ?? []).filter((x) => x.id !== it.id);
        base.move(relabelled(it, g, l.rows[b.row]!), a.col, b.col, columnIndex(column, cell, index));
        return;
      }
      base.move(it, from, to, index);
      if (from !== to) adjust(from, to);
    },
    add(it: ProjectItem, to: number) {
      if (grouping()?.kind === "local") {
        base.add(it, cellAt(to, cols()).col);
        return;
      }
      if (base.lanes[to]?.items.some((x) => x.id === it.id)) return;
      base.add(it, to);
      adjust(undefined, to);
    },
    drop(id: string) {
      if (grouping()?.kind === "field") {
        const k = base.lanes.findIndex((l) => l.items.some((x) => x.id === id));
        if (k >= 0) adjust(k, undefined);
      }
      base.drop(id);
    },
    columnTotal(c: number): number {
      if (grouping()?.kind === "field") return totals.cols[c] ?? 0;
      return base.lanes[c]?.total ?? 0;
    },
    cellTotal(k: number): number | null {
      const l = local.value;
      if (l) {
        const col = base.lanes[cellAt(k, cols()).col];
        return col?.next || col?.loading ? null : (l.cells[k]?.items.length ?? 0);
      }
      return base.lanes[k]?.total ?? 0;
    },
    columnMore(c: number): Lane | undefined {
      if (!local.value) return undefined;
      const col = base.lanes[c];
      return col?.next ? col : undefined;
    },
    afterIn(k: number, id: string): string | null {
      const list = local.value ? (base.lanes[cellAt(k, cols()).col]?.items ?? []) : (grid.lanes[k]?.items ?? []);
      const i = list.findIndex((x) => x.id === id);
      return i > 0 ? list[i - 1]!.id : null;
    },
    cellOf: (it: ProjectItem) => cellIndex(rowOfItem(it), colOfItem(it), cols()),
  });
  return grid as unknown as BoardGrid;
}
