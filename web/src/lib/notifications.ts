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
  direct: "you're in this conversation",
  review_requested: "your review was requested",
  assigned: "you were assigned",
  access: "you were given access",
  channel: "the channel was paged",
  here: "the channel was paged with @here",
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
  "chat.message.created": "wrote",
  "chat.message.edited": "edited a message",
};
export const what = (n: Notification) => EVENTS[n.event] ?? "edited it";

/** A conversation's, rather than an issue's or pull request's (CH4). */
export const isConversation = (n: Notification) => n.subject === "conversation";

/** What it is about: the channel or conversation, or the issue's title. */
export function subjectTitle(n: Notification) {
  if (!isConversation(n)) return n.title;
  if (n.conversation_kind === "task") return `An agent task's thread`;
  return n.conversation_kind === "channel" ? `#${n.conversation_name}` : `Direct message from ${n.actor.login}`;
}

/** Where it is: the channel's org, or the issue's repo and number. */
export function where(n: Notification) {
  if (!isConversation(n)) return `${n.repository}#${n.number}`;
  return n.conversation_kind === "channel" ? (n.org ?? "") : "Direct";
}

export function link(n: Notification) {
  if (isConversation(n)) return { name: "chat-conversation", params: { id: n.id } };
  const r = splitName(n.repository);
  const hash = n.comment_id ? `#comment-${n.comment_id}` : n.review_id ? `#review-${n.review_id}` : n.review_comment_id ? `#rc-${n.review_comment_id}` : "";
  return n.pull_request ? pullLink(r, n.number, "", hash) : issueLink(r, n.number, hash);
}

export function icon(n: Notification): { name: IconName; cls: string; label: string } {
  if (isConversation(n)) {
    return n.conversation_kind === "channel"
      ? { name: "comment-discussion", cls: "muted", label: "Channel" }
      : { name: "comment", cls: "muted", label: "Direct conversation" };
  }
  if (n.pull_request) {
    if (n.merged) return { name: "git-merge", cls: "merged", label: "Merged pull request" };
    if (n.issue_state === "closed") return { name: "git-pull-request-closed", cls: "text-danger", label: "Closed pull request" };
    return { name: "git-pull-request", cls: n.draft ? "muted" : "text-success", label: n.draft ? "Draft pull request" : "Open pull request" };
  }
  if (n.issue_state === "open") return { name: "issue-opened", cls: "text-success", label: "Open issue" };
  return { name: "issue-closed", cls: "muted", label: "Closed issue" };
}
