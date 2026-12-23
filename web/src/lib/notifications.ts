// The inbox: how each line reads, where it goes, and the header's count.
import { ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import type { IconName } from "@/icons.gen";
import { issueLink, pullLink } from "./links";
import { call } from "./load";
import { splitName } from "./refs";
import { session } from "./session";

export type Notification = components["schemas"]["Notification"];

export const unread = ref<{ count: number; more: boolean }>({ count: 0, more: false });

let last = 0;
/** Count again, at most every 15s unless forced. */
export async function refreshUnread(force = false) {
  if (!session.user) return void (unread.value = { count: 0, more: false });
  if (!force && Date.now() - last < 15_000) return;
  last = Date.now();
  try {
    const r = await call(api.GET("/user/notifications/count"));
    unread.value = { count: r.unread, more: r.more };
  } catch {
    // Not worth an error in the header.
  }
}

const REASONS: Record<Notification["reason"], string> = {
  mention: "you were mentioned",
  team_mention: "your team was mentioned",
  review_requested: "your review was requested",
  assigned: "you were assigned",
  author: "you opened it",
  participating: "you took part",
  subscribed: "you subscribed",
  watching: "you watch the repository",
};
export const reason = (n: Notification) => REASONS[n.reason];

const EVENTS: Record<string, string> = {
  "issue.opened": "opened it",
  "pull.opened": "opened it",
  "issue.closed": "closed it",
  "pull.closed": "closed it",
  "issue.reopened": "reopened it",
  "pull.reopened": "reopened it",
  "pull.merged": "merged it",
  "issue_comment.created": "commented",
  "pull_review_comment.created": "commented on the code",
  "pull_review.submitted": "reviewed it",
  "issue.assigned": "assigned it",
  "pull.review_requested": "asked for a review",
};
export const what = (n: Notification) => EVENTS[n.event] ?? "edited it";

export function link(n: Notification) {
  const r = splitName(n.repository);
  const hash = n.comment_id ? `#comment-${n.comment_id}` : n.review_id ? `#review-${n.review_id}` : n.review_comment_id ? `#rc-${n.review_comment_id}` : "";
  return n.pull_request ? pullLink(r, n.number, "", hash) : issueLink(r, n.number, hash);
}

export function icon(n: Notification): { name: IconName; cls: string; label: string } {
  if (n.pull_request) {
    if (n.merged) return { name: "git-merge", cls: "merged", label: "Merged pull request" };
    if (n.issue_state === "closed") return { name: "git-pull-request-closed", cls: "text-danger", label: "Closed pull request" };
    return { name: "git-pull-request", cls: n.draft ? "muted" : "text-success", label: n.draft ? "Draft pull request" : "Open pull request" };
  }
  if (n.issue_state === "open") return { name: "issue-opened", cls: "text-success", label: "Open issue" };
  return { name: "issue-closed", cls: "muted", label: "Closed issue" };
}
