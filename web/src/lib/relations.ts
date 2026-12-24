// Sub-issues and links between issues (planning, PL1): the small rules
// the issue page shows them by. The calls are in relationCalls.ts.
import type { Issue } from "@/api/types";

export type LinkKind = "blocked_by" | "blocking" | "related";

/** The timeline's kinds for these, each naming the other issue. */
export const RELATION_KINDS: string[] = [
  "parent_added", "parent_removed", "sub_issue_added", "sub_issue_removed", "blocked_by_added",
  "blocked_by_removed", "blocking_added", "blocking_removed", "related_added", "related_removed",
];

const SAYS: Record<string, string> = {
  parent_added: "added this as a sub-issue of",
  parent_removed: "removed this as a sub-issue of",
  sub_issue_added: "added a sub-issue",
  sub_issue_removed: "removed a sub-issue",
  blocked_by_added: "marked this as blocked by",
  blocked_by_removed: "marked this as no longer blocked by",
  blocking_added: "marked this as blocking",
  blocking_removed: "marked this as no longer blocking",
  related_added: "marked this as related to",
  related_removed: "marked this as no longer related to",
};

/** What a relation entry says, before the issue it names. */
export const relationText = (kind: string) => SAYS[kind] ?? kind.replace(/_/g, " ");

/** Another issue, as a person names it: by number in this repo, or owner/repo#n. */
export interface Named {
  repository?: string;
  number: number;
}

/** "#12", "12" or "acme/site#12"; undefined for anything else. */
export function parseRef(text: string): Named | undefined {
  const m = /^\s*(?:([\w.-]+\/[\w.-]+))?#?(\d{1,10})\s*$/.exec(text);
  if (!m || Number(m[2]) < 1) return undefined;
  return m[1] ? { repository: m[1], number: Number(m[2]) } : { number: Number(m[2]) };
}

/** "3 of 5", and how far along it is, rounded down. */
export function progress(s: Issue["sub_issues_summary"]): { text: string; percent: number } {
  return { text: `${s.completed} of ${s.total}`, percent: s.total ? Math.floor((s.completed * 100) / s.total) : 0 };
}

/** Whether to offer closing this issue: open, with sub-issues, all of them closed. */
export const allClosed = (i: Issue) => i.state === "open" && i.sub_issues_summary.total > 0 && i.sub_issues_summary.completed === i.sub_issues_summary.total;

/** The search that finds issues to link: open issues of the same owner first. */
export const pickerQuery = (owner: string, text: string) => `org:${owner} is:issue ${text.trim() || "is:open sort:updated"}`;
