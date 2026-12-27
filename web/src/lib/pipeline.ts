// A run's jobs as a graph by their needs: one node per job key (a
// matrix's jobs together), in columns by how many needs deep each is.
import { finished, type JobStatus } from "./actions.ts";

export interface PipelineJob {
  id: number;
  key: string;
  name: string;
  status: JobStatus;
  needs: string[];
  parent_id?: number;
  uses?: string;
}

export interface PipelineNode<J extends PipelineJob> {
  key: string;
  /** The key's jobs: one, or a matrix's. */
  jobs: J[];
  /** The jobs its calls called, at any depth, for a job that calls a workflow. */
  called: J[];
  status: JobStatus;
  needs: string[];
  column: number;
  row: number;
}

export interface Pipeline<J extends PipelineJob> {
  columns: PipelineNode<J>[][];
  edges: { from: string; to: string }[];
}

/** What a matrix's jobs (or a call's) come to: running while any is; else, while any hasn't finished, the earliest state one is in; else failure, cancelled, success, skipped. */
export function groupStatus(ss: JobStatus[]): JobStatus {
  if (!ss.length) return "blocked";
  if (ss.includes("running")) return "running";
  if (!ss.every(finished)) {
    for (const s of ["waiting", "queued", "blocked"] as const) if (ss.includes(s)) return s;
  }
  for (const s of ["failure", "cancelled", "success"] as const) if (ss.includes(s)) return s;
  return "skipped";
}

export function pipeline<J extends PipelineJob>(jobs: J[]): Pipeline<J> {
  const ids = new Set(jobs.map((j) => j.id));
  const top = jobs.filter((j) => !j.parent_id || !ids.has(j.parent_id));
  const byKey = new Map<string, PipelineNode<J>>();
  for (const j of top) {
    let n = byKey.get(j.key);
    if (!n) byKey.set(j.key, (n = { key: j.key, jobs: [], called: [], status: "blocked", needs: [], column: 0, row: 0 }));
    n.jobs.push(j);
    for (const k of j.needs) if (!n.needs.includes(k)) n.needs.push(k);
  }
  // A call's jobs, and theirs.
  const children = new Map<number, J[]>();
  for (const j of jobs) if (j.parent_id && ids.has(j.parent_id)) children.set(j.parent_id, [...(children.get(j.parent_id) ?? []), j]);
  const under = (j: J): J[] => (children.get(j.id) ?? []).flatMap((c) => [c, ...under(c)]);
  for (const n of byKey.values()) {
    n.needs = n.needs.filter((k) => byKey.has(k) && k !== n.key);
    n.called = n.jobs.flatMap(under);
    n.status = groupStatus(n.jobs.map((j) => j.status));
  }
  // Columns: the longest way back through needs (a cycle, which the server refuses, counts once).
  const depth = new Map<string, number>();
  const visiting = new Set<string>();
  const col = (k: string): number => {
    const known = depth.get(k);
    if (known !== undefined) return known;
    if (visiting.has(k)) return 0;
    visiting.add(k);
    const d = Math.max(-1, ...byKey.get(k)!.needs.map(col)) + 1;
    visiting.delete(k);
    depth.set(k, d);
    return d;
  };
  const columns: PipelineNode<J>[][] = [];
  for (const n of byKey.values()) {
    n.column = col(n.key);
    (columns[n.column] ??= []).push(n);
  }
  // Rows: each node near what it needs (the mean of their rows), else in the order planned.
  for (let c = 0; c < columns.length; c++) {
    const nodes = (columns[c] ??= []);
    if (c > 0) {
      const at = (n: PipelineNode<J>) => {
        const rows = n.needs.map((k) => byKey.get(k)!.row);
        return rows.length ? rows.reduce((a, b) => a + b, 0) / rows.length : Infinity;
      };
      const order = new Map(nodes.map((n, i) => [n, i]));
      nodes.sort((a, b) => at(a) - at(b) || order.get(a)! - order.get(b)!);
    }
    nodes.forEach((n, i) => (n.row = i));
  }
  const edges = [...byKey.values()].flatMap((n) => n.needs.map((from) => ({ from, to: n.key })));
  return { columns, edges };
}

/** A matrix job's name without its key's, when it starts with it: "build (linux, 1.25)" → "(linux, 1.25)". */
export function memberLabel(key: string, name: string): string {
  return name.startsWith(`${key} (`) ? name.slice(key.length + 1) : name;
}

/** A called job's name under the job that called it: "deploy / push" under deploy → "push". */
export function calledLabel(caller: string, name: string): string {
  return name.startsWith(`${caller} / `) ? name.slice(caller.length + 3) : name;
}
