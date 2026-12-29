// Evidence (docs/design/evidence.md, A2): what the page says about a
// piece of evidence and its versions, apart from the calls
// (evidenceCalls.ts): its type, a plan's progress, where a version came
// from, the anchor that opens one, its content's URL, and a line diff
// between two Markdown versions.
import type { IssueArtifact, IssueArtifactType, IssueArtifactVersion, MissingEvidence } from "@/api/types";
import type { IconName } from "@/icons.gen";
import type { DiffRow } from "./diff";
import type { RepoRef } from "./links";

export const TYPES: { type: IssueArtifactType; label: string; help: string }[] = [
  { type: "generic", label: "Markdown", help: "A report, a review, test results: Markdown, with images attached." },
  { type: "plan", label: "Plan", help: "Markdown whose checkboxes show as its progress." },
  { type: "link", label: "Link", help: "A name and a URL: a dashboard, a thread, a document elsewhere." },
  { type: "embedded_html", label: "HTML", help: "A self-contained HTML page, shown in a sandbox: no scripts, no network, images only as data: URLs." },
];

export const typeLabel = (t: IssueArtifactType): string => TYPES.find((x) => x.type === t)?.label ?? t;

export const TYPE_ICONS: Record<IssueArtifactType, IconName> = { generic: "file", plan: "checklist", link: "link", embedded_html: "code" };

/** Whether the type's body is Markdown, rendered by the server. */
export const isMarkdownType = (t: IssueArtifactType): boolean => t === "generic" || t === "plan";

/** The anchor of evidence n on its issue's page, as html_url has it. */
export const evidenceHash = (n: number): string => `#evidence-${n}`;

/** The evidence a page's hash opens, or undefined. */
export function evidenceFromHash(hash: string): number | undefined {
  const m = /^#evidence-([1-9]\d{0,9})$/.exec(hash);
  return m ? Number(m[1]) : undefined;
}

/** A plan's checkboxes, ticked and all, outside code. */
export function planProgress(body: string): { done: number; total: number } {
  let done = 0;
  let total = 0;
  let fence = "";
  for (const line of body.split("\n")) {
    const f = /^\s{0,3}(`{3,}|~{3,})/.exec(line);
    if (f) {
      if (!fence) fence = f[1]!;
      else if (f[1]!.startsWith(fence[0]!) && f[1]!.length >= fence.length) fence = "";
      continue;
    }
    if (fence) continue;
    const m = /^\s*(?:[-*+]|\d+[.)])\s+\[([ xX])\]\s/.exec(line + " ");
    if (!m) continue;
    total++;
    if (m[1] !== " ") done++;
  }
  return { done, total };
}

/**
 * A version's signature as the page shows it (A3 signs them): "signed"
 * only when Hagane verified it against a key it publishes now, so a
 * signature that doesn't check (a revoked key, one imported from another
 * Hagane) reads "Signature not verified". Pending and failed are both
 * waiting: the worker tries a failed one again.
 */
export type SignatureShown = "unsigned" | "pending" | "signed" | "unverified" | "failed";

export function signatureShown(s: Pick<IssueArtifactVersion["signature"], "state" | "verified">): SignatureShown {
  if (s.state === "signed") return s.verified ? "signed" : "unverified";
  return s.state;
}

export const SIGNATURE_WORDS: Record<SignatureShown, string> = {
  unsigned: "Unsigned",
  pending: "Waiting for signature",
  signed: "Signed",
  unverified: "Signature not verified",
  failed: "Signing failed, trying again",
};

/**
 * Why a required_evidence rule (A4) doesn't count a piece yet, as the
 * merge box says it. A rule needs the latest version, on the head, by one
 * of its writers from this repository, and signed where it says so.
 */
export const MISSING_WORDS: Record<MissingEvidence["reason"], string> = {
  missing: "missing",
  outdated: "not on the head: publish it again for this commit",
  writer: "not written by one of the rule's writers from this repository",
  pending: "waiting for signature",
  unsigned: "unsigned: the rule needs it signed",
  unverified: "its signature doesn't verify",
};

/** The pieces a pull request's merge blockers still need, each with its rule. */
export function missingEvidence(
  blockers: readonly { kind: string; ruleset: string; ruleset_id: string; evaluate: boolean; bypassed: boolean; evidence?: MissingEvidence[] }[],
): { key: string; item: MissingEvidence; ruleset: string; evaluate: boolean; bypassed: boolean }[] {
  return blockers
    .filter((b) => b.kind === "evidence")
    .flatMap((b) => (b.evidence ?? []).map((item) => ({ key: `${b.ruleset_id}:${item.name}`, item, ruleset: b.ruleset, evaluate: b.evaluate, bypassed: b.bypassed })));
}

/** Where a version came from, in Hagane's records: the run and job, the agent task. */
export function provenanceParts(v: Pick<IssueArtifactVersion, "provenance">): { run?: number; job?: string; task?: number; agent: boolean } {
  const p = v.provenance;
  return { ...(p.run ? { run: p.run } : {}), ...(p.job ? { job: p.job } : {}), ...(p.agent_task ? { task: p.agent_task } : {}), agent: p.agent };
}

/** The raw body of a version, as the content operation serves it. */
export function contentURL(r: RepoRef, number: number, pull: boolean, artifact: number, version: number): string {
  const p = [r.owner, r.repo].map(encodeURIComponent).join("/");
  return `/api/ui/repos/${p}/${pull ? "pulls" : "issues"}/${number}/artifacts/${artifact}/versions/${version}/content`;
}

/** Whether the evidence's latest version names a commit, and whether it's the head. */
export function commitState(a: Pick<IssueArtifact, "commit_oid" | "outdated">): "none" | "current" | "outdated" {
  if (!a.commit_oid) return "none";
  return a.outdated ? "outdated" : "current";
}

// --- The diff between two versions ---

/** How different two texts may be, in lines changed, before they aren't diffed. */
export const MAX_EDITS = 1000;
const CONTEXT = 3;

/**
 * The lines that changed from a to b, as the diff view's rows: hunks
 * with three lines of context around each change, as a patch has. Past
 * MAX_EDITS changed lines it answers undefined: show both instead.
 */
export function lineDiff(a: string, b: string): DiffRow[] | undefined {
  const x = splitLines(a);
  const y = splitLines(b);
  const ops = edits(x, y);
  if (!ops) return undefined;
  // Each line as it goes: kept, gone or added, with its numbers.
  const lines: Extract<DiffRow, { text: string; kind: "context" | "add" | "del" }>[] = [];
  let i = 0;
  let j = 0;
  for (const op of ops) {
    if (op === "=") lines.push({ kind: "context", oldLine: ++i, newLine: ++j, text: x[i - 1]! });
    else if (op === "-") lines.push({ kind: "del", oldLine: ++i, text: x[i - 1]! });
    else lines.push({ kind: "add", newLine: ++j, text: y[j - 1]! });
  }
  const changed = lines.map((l, k) => (l.kind !== "context" ? k : -1)).filter((k) => k >= 0);
  if (!changed.length) return [];
  // Hunks: runs of changes no more than twice the context apart.
  const rows: DiffRow[] = [];
  let start = 0;
  while (start < changed.length) {
    let end = start;
    while (end + 1 < changed.length && changed[end + 1]! - changed[end]! <= 2 * CONTEXT + 1) end++;
    const from = Math.max(0, changed[start]! - CONTEXT);
    const to = Math.min(lines.length - 1, changed[end]! + CONTEXT);
    const part = lines.slice(from, to + 1);
    const olds = part.filter((l) => l.kind !== "add").length;
    const news = part.filter((l) => l.kind !== "del").length;
    const oldStart = olds ? part.find((l) => l.oldLine)!.oldLine! : lastOld(lines, from);
    const newStart = news ? part.find((l) => l.newLine)!.newLine! : lastNew(lines, from);
    rows.push({ kind: "hunk", header: `@@ -${oldStart},${olds} +${newStart},${news} @@`, oldStart, newStart });
    rows.push(...part);
    start = end + 1;
  }
  return rows;
}

function splitLines(s: string): string[] {
  if (s === "") return [];
  const l = s.split("\n");
  if (l[l.length - 1] === "") l.pop();
  return l;
}

const lastOld = (lines: { oldLine?: number }[], before: number) => {
  for (let k = before - 1; k >= 0; k--) if (lines[k]!.oldLine) return lines[k]!.oldLine!;
  return 0;
};
const lastNew = (lines: { newLine?: number }[], before: number) => {
  for (let k = before - 1; k >= 0; k--) if (lines[k]!.newLine) return lines[k]!.newLine!;
  return 0;
};

/** The shortest edit from x to y (Myers), as =, - and +; undefined past MAX_EDITS. */
function edits(x: string[], y: string[]): ("=" | "-" | "+")[] | undefined {
  // The same lines at either end need no search.
  let head = 0;
  while (head < x.length && head < y.length && x[head] === y[head]) head++;
  let tail = 0;
  while (tail < x.length - head && tail < y.length - head && x[x.length - 1 - tail] === y[y.length - 1 - tail]) tail++;
  const a = x.slice(head, x.length - tail);
  const b = y.slice(head, y.length - tail);
  const n = a.length;
  const m = b.length;
  const max = Math.min(n + m, MAX_EDITS);
  const off = max + 1;
  const v = new Int32Array(2 * max + 3);
  // Each round's V as it began, only the diagonals it reads: k-1..k+1 for |k| <= d.
  const trace: Int32Array[] = [];
  let found = n === 0 && m === 0;
  for (let d = 0; d <= max && !found; d++) {
    trace.push(v.slice(off - d - 1, off + d + 2));
    for (let k = -d; k <= d; k += 2) {
      let i = k === -d || (k !== d && v[off + k - 1]! < v[off + k + 1]!) ? v[off + k + 1]! : v[off + k - 1]! + 1;
      let j = i - k;
      while (i < n && j < m && a[i] === b[j]) {
        i++;
        j++;
      }
      v[off + k] = i;
      if (i >= n && j >= m) {
        found = true;
        break;
      }
    }
  }
  if (!found) return undefined;
  // Back through the trace, from the end.
  const mid: ("=" | "-" | "+")[] = [];
  let i = n;
  let j = m;
  for (let d = trace.length - 1; d >= 0 && (i > 0 || j > 0); d--) {
    const t = trace[d]!;
    const at = (k: number) => t[k + d + 1]!;
    const k = i - j;
    const prevK = k === -d || (k !== d && at(k - 1) < at(k + 1)) ? k + 1 : k - 1;
    const pi = d === 0 ? 0 : at(prevK);
    const pj = pi - prevK;
    while (i > pi && j > pj) {
      mid.push("=");
      i--;
      j--;
    }
    if (d > 0) {
      if (i === pi) mid.push("+");
      else mid.push("-");
      i = pi;
      j = pj;
    }
  }
  while (i > 0 && j > 0) {
    mid.push("=");
    i--;
    j--;
  }
  mid.reverse();
  return [...Array<"=">(head).fill("="), ...mid, ...Array<"=">(tail).fill("=")];
}
