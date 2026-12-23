// References between issues and pull requests: a timeline's "referenced"
// entry, and what closes what.
import type { components } from "@/api/schema";
import type { TimelineItem } from "@/api/types";
import { issueLink, pullLink, type RepoRef } from "./links.ts";

export type IssueLink = components["schemas"]["IssueLink"];

export interface Referrer {
  repo: RepoRef;
  number: number;
  title: string;
  state: "open" | "closed";
  pull: boolean;
  merged: boolean;
  /** The anchor on its page of the comment or review that made the reference; "" for its description. */
  hash: string;
}

/** A full name's owner and repo. */
export function splitName(full: string): RepoRef {
  const i = full.indexOf("/");
  return { owner: full.slice(0, i), repo: full.slice(i + 1) };
}

/** What a "referenced" entry says refers to this; undefined for one that says nothing. */
export function referrer(t: TimelineItem): Referrer | undefined {
  const d = (t.data ?? {}) as Record<string, unknown>;
  if (typeof d.repository !== "string" || typeof d.number !== "number") return undefined;
  return {
    repo: splitName(d.repository),
    number: d.number,
    title: typeof d.title === "string" ? d.title : "",
    state: d.state === "closed" ? "closed" : "open",
    pull: d.pull_request === true,
    merged: d.merged === true,
    hash:
      typeof d.comment_id === "string" ? `#comment-${d.comment_id}`
      : typeof d.review_id === "string" ? `#review-${d.review_id}`
      : typeof d.review_comment_id === "string" ? `#rc-${d.review_comment_id}`
      : "",
  };
}

/** Where the entry goes: the comment or review that made the reference, when one did. */
export function referrerLink(r: Referrer) {
  return r.pull ? pullLink(r.repo, r.number, "", r.hash) : issueLink(r.repo, r.number, r.hash);
}

/** #12 in its own repo, acme/widgets#12 from another. */
export const shortRef = (from: RepoRef, to: RepoRef, number: number) =>
  from.owner.toLowerCase() === to.owner.toLowerCase() && from.repo.toLowerCase() === to.repo.toLowerCase() ? `#${number}` : `${to.owner}/${to.repo}#${number}`;
