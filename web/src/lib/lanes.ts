// A view's items in lanes: a board's columns, a table's groups, or one
// lane of every item. Each lane pages on its own query (the view's filter,
// and the lane's term). The counts are the API's, of what the reader can
// read: for lanes by a field, one counts_by call gives every lane's; for
// one lane, its first page asks for total_count.
import { reactive, watch } from "vue";
import type { ProjectItem } from "@/api/types";
import { ApiError } from "./load";
import { listItems, type ProjectAt } from "./projectCalls";
import { countFor, laneQuery, placed, type LaneSpec } from "./projects";

export interface Lane extends LaneSpec {
  items: ProjectItem[];
  total: number;
  next: string | undefined;
  loading: boolean;
  error: ApiError | undefined;
}

export interface LaneSource {
  at: ProjectAt;
  /** The view whose filter, sort and order apply; none when the filter shown is another. */
  view?: number | undefined;
  /** A filter of the page's own: one being edited, a slice. */
  q: string;
  specs: LaneSpec[];
  archived?: boolean | undefined;
  /** The field the lanes are the values of: counted by it in one call. */
  countsBy?: string | undefined;
}

export interface Lanes {
  lanes: Lane[];
  reload: () => Promise<void>;
  more: (lane: Lane) => Promise<void>;
  /**
   * A lane's first page read again, in place: after a move the view's sort
   * places, not the drop. Pages beyond the first are read again by Show more.
   */
  refresh: (lane: number) => Promise<void>;
  /** An item changed: shown as the API answered. */
  replace: (it: ProjectItem) => void;
  /** An item moved from one lane to a place in another (or the same). */
  move: (it: ProjectItem, from: number, to: number, index: number) => void;
  /** An item added to a lane, at its end. */
  add: (it: ProjectItem, to: number) => void;
  /** An item gone from the view. */
  drop: (id: string) => void;
}

const LIMIT = 50;
const asError = (e: unknown) => (e instanceof ApiError ? e : new ApiError(0, { title: "Error", detail: String(e) }));

export function useLanes(source: () => LaneSource | undefined): Lanes {
  let seq = 0;
  const state: Lanes = reactive({
    lanes: [] as Lane[],
    reload,
    more,
    refresh,
    replace(it: ProjectItem) {
      for (const l of state.lanes) {
        const k = l.items.findIndex((x) => x.id === it.id);
        if (k >= 0) l.items[k] = it;
      }
    },
    move(it: ProjectItem, from: number, to: number, index: number) {
      const a = state.lanes[from];
      const b = state.lanes[to];
      if (!a || !b) return;
      if (from === to) {
        a.items = placed(a.items, it, index);
        return;
      }
      a.items = a.items.filter((x) => x.id !== it.id);
      a.total = Math.max(0, a.total - 1);
      b.items = placed(b.items, it, index);
      b.total += 1;
    },
    add(it: ProjectItem, to: number) {
      const b = state.lanes[to];
      if (!b || b.items.some((x) => x.id === it.id)) return;
      b.items.push(it);
      b.total += 1;
    },
    drop(id: string) {
      for (const l of state.lanes) {
        if (l.items.some((x) => x.id === id)) {
          l.items = l.items.filter((x) => x.id !== id);
          l.total = Math.max(0, l.total - 1);
        }
      }
    },
  }) as Lanes;

  const ask = (s: LaneSource, spec: LaneSpec, cursor?: string, count = false) =>
    listItems(s.at, { view: s.view, q: laneQuery(s.q, spec.q), archived: s.archived, limit: LIMIT, cursor, count });

  // Every lane's count in one call, by the lanes' field.
  async function counts(s: LaneSource, mine: number) {
    try {
      const p = await listItems(s.at, { view: s.view, q: s.q, archived: s.archived, limit: 1, countsBy: s.countsBy });
      if (mine !== seq) return;
      for (const lane of state.lanes) lane.total = countFor(p.counts ?? [], lane);
    } catch (e) {
      if (mine === seq) for (const lane of state.lanes) lane.error ??= asError(e);
    }
  }

  async function reload() {
    const s = source();
    const mine = ++seq;
    if (!s) {
      state.lanes = [];
      return;
    }
    state.lanes = s.specs.map((spec) => ({ ...spec, items: [], total: 0, next: undefined, loading: true, error: undefined }));
    const one = !s.countsBy;
    await Promise.all([
      ...(one ? [] : [counts(s, mine)]),
      ...state.lanes.map(async (lane, k) => {
        try {
          const p = await ask(s, s.specs[k]!, undefined, one);
          if (mine !== seq) return;
          Object.assign(lane, { items: p.items, next: p.next_cursor ?? undefined, ...(one ? { total: p.total_count ?? p.items.length } : {}) });
        } catch (e) {
          if (mine === seq) lane.error = asError(e);
        } finally {
          if (mine === seq) lane.loading = false;
        }
      }),
    ]);
  }

  async function refresh(k: number) {
    const s = source();
    const lane = state.lanes[k];
    const spec = s?.specs[k];
    if (!s || !lane || !spec) return;
    const mine = seq;
    const p = await ask(s, spec);
    if (mine !== seq) return;
    lane.items = p.items;
    lane.next = p.next_cursor ?? undefined;
  }

  async function more(lane: Lane) {
    const s = source();
    if (!s || !lane.next || lane.loading) return;
    const mine = seq;
    lane.loading = true;
    try {
      const p = await ask(s, lane, lane.next);
      if (mine !== seq) return;
      // An item moved here meanwhile may come again: keep one of each.
      lane.items.push(...p.items.filter((x) => !lane.items.some((y) => y.id === x.id)));
      lane.next = p.next_cursor ?? undefined;
    } catch (e) {
      if (mine === seq) lane.error = asError(e);
    } finally {
      if (mine === seq) lane.loading = false;
    }
  }

  watch(
    () => JSON.stringify(source() ?? null),
    () => void reload(),
    { immediate: true },
  );
  return state;
}
