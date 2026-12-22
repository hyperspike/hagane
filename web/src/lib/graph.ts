// The Graph tab's helpers: reading a code graph report (getGraphReport)
// for display. Pure, so node --test covers them.
import type { GraphCommunity, GraphReport } from "../api/types";

// A branch with no graph yet is a 404 with this code, unlike a repo the
// caller can't see (not_found): the page shows an empty state for it.
export const isNoGraph = (e: { status: number; problem?: { code?: string } | undefined } | undefined) =>
  e?.status === 404 && e.problem?.code === "graph_not_built";

const count = new Intl.NumberFormat("en-US");
export const formatCount = (n: number) => count.format(n);

// A node kind as words: enum_member is "enum member".
export const kindLabel = (kind: string) => kind.replace(/_/g, " ");

export interface KindCount {
  kind: string;
  count: number;
}

// The most numerous node kinds, largest first (ties by name), the rest
// folded into one "other". Files are counted separately, so they are left
// out.
export function topKinds(byKind: Record<string, number>, n = 6): KindCount[] {
  const all = Object.entries(byKind)
    .filter(([k, c]) => k !== "file" && c > 0)
    .map(([kind, c]) => ({ kind, count: c }))
    .sort((a, b) => b.count - a.count || a.kind.localeCompare(b.kind));
  if (all.length <= n) return all;
  const rest = all.slice(n - 1).reduce((s, k) => s + k.count, 0);
  return [...all.slice(0, n - 1), { kind: "other", count: rest }];
}

// A bar's width, as a percentage of the largest, never below a sliver so
// that every row shows one.
export function share(value: number, max: number): number {
  if (max <= 0 || value <= 0) return 0;
  return Math.max(2, Math.round((value / max) * 100));
}

// "9.4×" the average node's PageRank.
export const hubScore = (s: number | undefined) => (s === undefined ? "" : `${s >= 10 ? s.toFixed(0) : s.toFixed(1)}×`);

// The communities by id, for labelling hubs.
export const communitiesById = (cs: readonly GraphCommunity[]) => new Map(cs.map((c) => [c.id, c]));

// The fragment id of a community's row, so hubs can link to it.
export const communityAnchor = (id: number) => `community-${id}`;

// What the report can show yet: the counts are there from the first build,
// hubs, communities and surprises only after its analytics.
export type ReportState = "ready" | "pending" | "refreshing";
export function reportState(r: Pick<GraphReport, "analytics_pending" | "refreshing">): ReportState {
  if (r.analytics_pending) return "pending";
  if (r.refreshing) return "refreshing";
  return "ready";
}
