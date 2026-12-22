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

// ---- symbol pages --------------------------------------------------------

type Direction = "out" | "in";

// Edge kinds in words, each way: "calls" is "Calls" out and "Called by" in.
const EDGE_WORDS: Record<string, [outgoing: string, incoming: string]> = {
  calls: ["Calls", "Called by"],
  tests: ["Tests", "Tested by"],
  implements: ["Implements", "Implemented by"],
  inherits: ["Inherits from", "Inherited by"],
  references: ["References", "Referenced by"],
  imports: ["Imports", "Imported by"],
  defines: ["Defines", "Defined by"],
  contains: ["Contains", "Contained in"],
  uses: ["Uses", "Used by"],
  extends: ["Extends", "Extended by"],
  embeds: ["Embeds", "Embedded in"],
  queries: ["Queries", "Queried by"],
  configures: ["Configures", "Configured by"],
  documents: ["Documents", "Documented by"],
  depends_on: ["Depends on", "Depended on by"],
  generated_from: ["Generated from", "Generates"],
};

// The order groups are shown in: who depends on it first, then what it
// depends on, structure last. Kinds not listed follow, by name.
const GROUP_ORDER = [
  "in:calls", "out:calls", "in:tests", "out:tests", "out:implements", "in:implements", "out:inherits", "in:inherits",
  "in:references", "out:references", "in:imports", "out:imports", "out:defines", "in:defines", "in:contains", "out:contains",
];

const capital = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

export function edgeLabel(direction: Direction, kind: string): string {
  const w = EDGE_WORDS[kind];
  if (w) return direction === "out" ? w[0] : w[1];
  const k = capital(kindLabel(kind));
  return direction === "out" ? k : `${k} (incoming)`;
}

export interface NeighborGroup<N> {
  id: string; // direction:kind
  direction: Direction;
  kind: string;
  label: string;
  items: N[];
}

// Neighbours grouped by direction and edge kind, in GROUP_ORDER, each
// group keeping the server's order.
export function groupNeighbors<N extends { direction: Direction; edge_kind: string }>(ns: readonly N[]): NeighborGroup<N>[] {
  const groups = new Map<string, NeighborGroup<N>>();
  for (const n of ns) {
    const id = `${n.direction}:${n.edge_kind}`;
    let g = groups.get(id);
    if (!g) groups.set(id, (g = { id, direction: n.direction, kind: n.edge_kind, label: edgeLabel(n.direction, n.edge_kind), items: [] }));
    g.items.push(n);
  }
  const rank = (id: string) => {
    const i = GROUP_ORDER.indexOf(id);
    return i < 0 ? GROUP_ORDER.length : i;
  };
  return [...groups.values()].sort((a, b) => rank(a.id) - rank(b.id) || a.id.localeCompare(b.id));
}

// ---- the subgraph diagram ------------------------------------------------

export interface LayoutNode {
  key: string;
  column: number; // 0 is the root; negative columns use it, positive ones it uses
  row: number;
}

export interface Layout {
  nodes: Map<string, LayoutNode>;
  columns: number[]; // the columns in use, left to right
  rows: number; // the most rows any column has
}

// Places a subgraph around its root in columns: what the root uses to its
// right by hops along outgoing edges, what uses it to its left by hops
// along incoming ones. A node reached both ways takes the nearer side
// (outgoing on a tie); one reached only through a turn takes the column
// beside the node it was reached from. Rows keep the server's order,
// nearest and busiest first.
export function layoutSubgraph(root: string, keys: readonly string[], edges: readonly { src: string; dst: string }[]): Layout {
  const out = new Map<string, string[]>();
  const into = new Map<string, string[]>();
  for (const e of edges) {
    if (e.src === e.dst) continue;
    (out.get(e.src) ?? out.set(e.src, []).get(e.src)!).push(e.dst);
    (into.get(e.dst) ?? into.set(e.dst, []).get(e.dst)!).push(e.src);
  }
  const known = new Set(keys);
  known.add(root);
  const hops = (next: Map<string, string[]>) => {
    const d = new Map<string, number>([[root, 0]]);
    for (let frontier = [root]; frontier.length; ) {
      const after: string[] = [];
      for (const k of frontier)
        for (const n of next.get(k) ?? [])
          if (known.has(n) && !d.has(n)) {
            d.set(n, d.get(k)! + 1);
            after.push(n);
          }
      frontier = after;
    }
    return d;
  };
  const fwd = hops(out);
  const back = hops(into);
  const column = new Map<string, number>([[root, 0]]);
  for (const k of known) {
    if (k === root) continue;
    const f = fwd.get(k);
    const b = back.get(k);
    if (f !== undefined && (b === undefined || f <= b)) column.set(k, f);
    else if (b !== undefined) column.set(k, -b);
  }
  // The rest hang off a placed neighbour, a column further from the root.
  for (let changed = true; changed; ) {
    changed = false;
    for (const k of known) {
      if (column.has(k)) continue;
      const via = [...(out.get(k) ?? []), ...(into.get(k) ?? [])].find((n) => column.has(n));
      if (via === undefined) continue;
      const c = column.get(via)!;
      column.set(k, c >= 0 ? c + 1 : c - 1);
      changed = true;
    }
  }
  const nodes = new Map<string, LayoutNode>();
  const used = new Map<number, number>();
  for (const k of [root, ...keys.filter((k) => k !== root)]) {
    const c = column.get(k);
    if (c === undefined) continue;
    const row = used.get(c) ?? 0;
    used.set(c, row + 1);
    nodes.set(k, { key: k, column: c, row });
  }
  return { nodes, columns: [...used.keys()].sort((a, b) => a - b), rows: Math.max(0, ...used.values()) };
}

// ---- paths ---------------------------------------------------------------

export type PathDirection = "forward" | "reverse" | "converging" | "diverging";

// What a path's shape means, in a sentence about its two ends.
export function pathSentence(direction: PathDirection | undefined, from: string, to: string, meet?: string): string {
  switch (direction) {
    case "forward":
      return `${from} reaches ${to}.`;
    case "reverse":
      return `${to} reaches ${from}.`;
    case "converging":
      return `${from} and ${to} both reach ${meet ?? "a common node"}.`;
    case "diverging":
      return `${meet ?? "A common node"} reaches both ${from} and ${to}.`;
  }
  return "";
}

// ---- search --------------------------------------------------------------

// The node kinds the search offers as filters: the declarations people
// look for most. The API takes any kind.
export const SEARCH_KINDS = ["function", "method", "struct", "interface", "class", "type_alias", "component", "route", "table", "query", "test", "file"] as const;

// The edges a diagram follows by default: what code uses, not what files
// and packages contain.
export const DIAGRAM_EDGE_KINDS = [
  "calls", "references", "imports", "implements", "inherits", "extends", "embeds", "returns",
  "routes", "queries", "rpc", "uses", "tests", "configures", "depends_on",
] as const;

// ---- asking the graph ----------------------------------------------------

export interface AnswerNode {
  key: string;
  kind: string;
  file: string;
  line: number | undefined;
  text: string; // its signature or first line
}
export interface AnswerSource {
  key: string;
  file: string;
  start: number;
  end: number;
  lines: string[];
  omitted: string[]; // "[lines …left out…]" notes
}
export interface AnswerEdge {
  src: string;
  kind: string;
  dst: string;
  note: string; // such as "inferred 90"
}
export interface Answer {
  nodes: AnswerNode[];
  sources: AnswerSource[];
  edges: AnswerEdge[];
  other: string[]; // lines in no section the page knows
}

const NODE_LINE = /^(\S+) \[([^\]]+)\] (\S+?)(?::(\d+))?(?: {2}(.*))?$/;
const SOURCE_HEAD = /^--- (\S+) {2}(\S+?):(\d+)-(\d+)$/;
const EDGE_LINE = /^(\S+) -(\S+?)-> (\S+)(?: \((.*)\))?$/;

// queryGraph's answer, as text made for agents, in its sections: the
// nodes best first, quoted source, and the edges among them. Lines the
// sections don't account for are kept in other, so nothing is lost.
export function parseAnswer(text: string): Answer {
  const a: Answer = { nodes: [], sources: [], edges: [], other: [] };
  let section = "";
  let src: AnswerSource | undefined;
  for (const raw of text.split("\n")) {
    const line = raw.replace(/\r$/, "");
    if (/^(nodes \(best first\)|source|edges):$/.test(line)) {
      section = line.startsWith("nodes") ? "nodes" : line.slice(0, -1);
      src = undefined;
      continue;
    }
    if (section === "nodes") {
      const m = NODE_LINE.exec(line);
      if (m) {
        a.nodes.push({ key: m[1]!, kind: m[2]!, file: m[3]!, line: m[4] ? Number(m[4]) : undefined, text: m[5] ?? "" });
        continue;
      }
    } else if (section === "source") {
      const m = SOURCE_HEAD.exec(line);
      if (m) {
        src = { key: m[1]!, file: m[2]!, start: Number(m[3]), end: Number(m[4]), lines: [], omitted: [] };
        a.sources.push(src);
        continue;
      }
      if (src) {
        if (/^\[lines .* left out.*\]$/.test(line)) src.omitted.push(line.slice(1, -1));
        else src.lines.push(line);
        continue;
      }
    } else if (section === "edges") {
      const m = EDGE_LINE.exec(line);
      if (m) {
        a.edges.push({ src: m[1]!, kind: m[2]!, dst: m[3]!, note: m[4] ?? "" });
        continue;
      }
    }
    if (line.trim()) a.other.push(line);
  }
  // A source block's trailing blank lines are the gap before the next.
  for (const s of a.sources) while (s.lines.length && !s.lines.at(-1)!.trim()) s.lines.pop();
  return a;
}

// A key's short name: what follows the last "::", or the key.
export const keyName = (key: string) => {
  const i = key.lastIndexOf("::");
  return i < 0 ? key : key.slice(i + 2);
};

// ---- code search ---------------------------------------------------------

// Lines matched in path and line order, as runs by file.
export function byFile<M extends { file: string }>(matches: readonly M[]): { file: string; matches: M[] }[] {
  const out: { file: string; matches: M[] }[] = [];
  for (const m of matches) {
    const last = out.at(-1);
    if (last?.file === m.file) last.matches.push(m);
    else out.push({ file: m.file, matches: [m] });
  }
  return out;
}

export type SearchMode = "names" | "text" | "meaning";
export const searchMode = (v: string): SearchMode => (v === "text" || v === "meaning" ? v : "names");
