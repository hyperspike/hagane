// What the import pages say (docs/design/importers.md §3, §8).
import type { components } from "@/api/schema";

type S = components["schemas"];
export type ImportConnection = S["ImportConnection"];
export type Import = S["Import"];
export type ImportRepo = S["ImportRepo"];

const states: Record<Import["state"], string> = {
  planning: "Planning",
  planned: "Ready to start",
  importing: "Importing",
  imported: "Arrived, not finished",
  finished: "Finished",
  cancelled: "Cancelled",
};
export const stateText = (i: Pick<Import, "state">): string => states[i.state];

/** Whether the server is at work on it, so the page should look again. */
export const working = (i: Pick<Import, "state">): boolean => i.state === "planning" || i.state === "importing";

const phases: Record<ImportRepo["phase"], string> = { repo: "Making the repository", git: "Fetching its history", labels: "Bringing its labels and milestones", issues: "Bringing its issues and pull requests", comments: "Bringing the comments", pulls: "Bringing its pull requests and their reviews", events: "Bringing the timelines", reactions: "Bringing the reactions", refs: "Following references between them", planning: "Bringing sub-issues, types, fields and projects", lfs: "Bringing its Git LFS files", scan: "Scanning its history for secrets" };

/** Whether its plan found something that keeps it from starting. */
export const cantStart = (r: Pick<ImportRepo, "state" | "plan">): boolean => r.state === "planned" && r.plan.some((n) => n.level === "error");

/** Where one repo stands. */
export function repoText(r: Pick<ImportRepo, "state" | "phase" | "problem" | "plan">): string {
  switch (r.state) {
    case "planning":
      return "Looking at it";
    case "planned":
      return cantStart(r) ? "Can't start" : "Ready";
    case "importing":
      return r.problem ? "Waiting to try again" : phases[r.phase];
    case "imported":
      return "Arrived";
    case "failed":
      return "Failed";
    case "finished":
      return "Open";
    case "cancelled":
      return "Cancelled";
  }
}

/** What came over besides git: "3 issues, 14 comments". */
export function broughtText(r: ImportRepo["report"]): string {
  const of = (n: number | undefined, one: string) => (n ? [`${n.toLocaleString("en")} ${one}${n === 1 ? "" : "s"}`] : []);
  return [...of(r.issues?.arrived, "issue"), ...of(r.pulls?.arrived, "pull request"), ...of(r.reviews?.arrived, "review"), ...of(r.line_comments?.arrived, "line comment"), ...of(r.comments?.arrived, "comment"), ...of(r.reactions?.arrived, "reaction"), ...of(r.labels?.arrived, "label"), ...of(r.milestones?.arrived, "milestone"), ...of(r.sub_issues?.arrived, "sub-issue"), ...of(r.issue_links?.arrived, "issue link"), ...of(r.projects?.arrived, "project"), ...of(r.project_items?.arrived, "project item"), ...of(r.lfs?.arrived, "Git LFS file")].join(", ");
}

/** What keeps an import from starting, a sentence each. */
export function blockers(i: Pick<Import, "accept_missing_lfs"> & { repos?: Pick<ImportRepo, "source" | "state" | "plan">[] }): string[] {
  const out: string[] = [];
  const planned = (i.repos ?? []).filter((r) => r.state === "planned");
  for (const r of planned) for (const n of r.plan) if (n.level === "error") out.push(`${r.source}: ${n.message}`);
  const lfs = planned.filter((r) => r.plan.some((n) => n.code === "lfs_off"));
  if (lfs.length && !i.accept_missing_lfs) out.push(`${lfs.map((r) => r.source).join(", ")}: accept that its Git LFS files won't come over.`);
  return out;
}

/** Whether to ask if repos may arrive without some of their Git LFS files. */
export const asksLfs = (i: { repos?: Pick<ImportRepo, "state" | "phase" | "plan">[] }): boolean =>
  (i.repos ?? []).some((r) => r.plan.some((n) => n.code === "lfs" || n.code === "lfs_off") || (r.state === "failed" && r.phase === "lfs"));

/** 1536 KiB as "1.5 MB", as GitHub's own sizes are about right only. */
export function sizeText(kib: number): string {
  if (kib < 1024) return `${kib} KB`;
  const mb = kib / 1024;
  return mb < 1024 ? `${mb < 10 ? mb.toFixed(1) : Math.round(mb)} MB` : `${(mb / 1024).toFixed(1)} GB`;
}

/** Whether a token runs out within two weeks. */
export const expiresSoon = (at: string | undefined, now = Date.now()): boolean => !!at && Date.parse(at) - now < 14 * 24 * 3600 * 1000;

/** Whether this host lets an App be registered from here (web.CSP). */
export const canRegister = (host: string): boolean => /^https:\/\/github\.com\/?$/i.test(host.trim());

const leftKinds: Record<NonNullable<ImportRepo["report"]["left_out"]>[number]["kind"], [string, string]> = {
  sub_issue: ["sub-issue", "sub-issues"], issue_link: ["issue link", "issue links"], issue_type: ["issue type", "issue types"],
  issue_field: ["issue field", "issue fields"], field_value: ["field value", "field values"], project: ["project", "projects"],
  project_item: ["project item", "project items"], project_field: ["project field", "project fields"], project_view: ["project view", "project views"],
  project_workflow: ["project workflow", "project workflows"], epic: ["epic", "epics"], board: ["board list", "board lists"],
  iteration: ["iteration", "iterations"], weight: ["weight", "weights"], status: ["status", "statuses"], custom_field: ["custom field", "custom fields"],
};

/** What has no home here, a line each: how many of what, and why. */
export function leftOutLines(r: ImportRepo["report"]): string[] {
  return (r.left_out ?? []).map((l) => {
    const [one, many] = leftKinds[l.kind] ?? [l.kind, l.kind];
    const what = l.count > 0 ? `${l.count.toLocaleString("en")} ${l.count === 1 ? one : many}` : `Its ${many}`;
    return `${what}: ${l.why}`;
  });
}

/** What waits for another repository of the import, "" for nothing. */
export function waitingText(r: ImportRepo["report"]): string {
  const n = (r.sub_issues?.waiting ?? 0) + (r.issue_links?.waiting ?? 0);
  if (!n) return "";
  return n === 1
    ? "1 sub-issue or link waits for another repository of the import, and comes when it does."
    : `${n.toLocaleString("en")} sub-issues and links wait for other repositories of the import, and come when they do.`;
}
