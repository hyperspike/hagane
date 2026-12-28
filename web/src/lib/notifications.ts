// The inbox: how each line reads, where it goes, and the header's count.
import { ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import type { IconName } from "@/icons.gen";
import type { RouteLocationRaw } from "vue-router";
import { advisoryLink, issueLink, orgAgentLink, orgTeamLink, ownerLink, pullLink, releaseLink, repoLink } from "./links";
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
  security: "you manage its security advisories",
};
export const reason = (n: Notification) => (n.access_kind === "storage" ? "you own the organization" : REASONS[n.reason]);
/** Who the line is about: the actor, or for storage, the org. */
export const byWhom = (n: Notification) => (n.access_kind === "storage" ? (n.access_name ?? "") : n.actor.login);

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
  "access.org": "added you to the organization",
  "access.team": "added you to the team",
  "access.repo": "gave you a role on the repository",
  "access.agent": "made you the agent's manager",
  "access.token.approved": "approved your token",
  "access.token.denied": "denied your token",
  "access.token.revoked": "revoked your token's approval",
  "access.tenant_key.unavailable": "can't use the enterprise's own key: its data is locked",
  "access.tenant_key.available": "can use the enterprise's own key again",
  "release.published": "published a release",
  "advisory.reported": "reported a vulnerability",
  "advisory.accepted": "accepted the report",
  "advisory.published": "published it",
  "advisory.closed": "closed it",
  "advisory.reopened": "reopened it",
  "advisory.commented": "commented",
  "advisory.collaborator_added": "added a collaborator",
  "storage.warning": "is near its storage limit",
  "storage.full": "is at its storage limit: pushes and uploads are refused",
};
export const what = (n: Notification) => EVENTS[n.event] ?? "edited it";

/** A conversation's, rather than an issue's or pull request's (CH4). */
export const isConversation = (n: Notification) => n.subject === "conversation";
/** Access you were given (CH4 part two): to an org, a team, a repo or an agent. */
export const isAccess = (n: Notification) => n.subject === "access";
/** A release of a repo you watch (D6). */
export const isRelease = (n: Notification) => n.subject === "release";
/** A security advisory or private vulnerability report you're an insider of. */
export const isAdvisory = (n: Notification) => n.subject === "advisory";

const ACCESS: Record<string, string> = { org: "Organization", team: "Team", repo: "Repository", agent: "Agent", token: "Token", tenant_key: "Enterprise key" };
/** An org's storage nearing or at its limit, told to its owners. */
const isStorage = (n: Notification) => n.access_kind === "storage";

/** What it is about: the channel or conversation, or the issue's title. */
export function subjectTitle(n: Notification) {
  if (isAccess(n)) {
    // A token's: org/its name, which may hold a slash.
    if (n.access_kind === "token") return (n.access_name ?? "").replace("/", ": ");
    return n.access_name ?? "";
  }
  if (!isConversation(n)) return n.title;
  if (n.conversation_kind === "task") return `An agent task's thread`;
  return n.conversation_kind === "channel" ? `#${n.conversation_name}` : `Direct message from ${n.actor.login}`;
}

/** Where it is: the channel's org, or the issue's repo and number. */
export function where(n: Notification) {
  if (isAccess(n) && isStorage(n)) return "Storage";
  if (isAccess(n)) {
    if (n.access_kind === "token") return "Token approval";
    if (n.access_kind === "tenant_key") return "Enterprise key";
    return `${ACCESS[n.access_kind ?? ""] ?? "Access"} access`;
  }
  if (isRelease(n)) return `${n.repository} release`;
  if (isAdvisory(n)) return `${n.repository} ${n.advisory_ghsa_id ?? ""}`;
  if (!isConversation(n)) return `${n.repository}#${n.number}`;
  return n.conversation_kind === "channel" ? (n.org ?? "") : "Direct";
}

export function link(n: Notification): RouteLocationRaw {
  if (isAccess(n)) {
    const [a = "", b = ""] = (n.access_name ?? "").split("/");
    if (n.access_kind === "team") return orgTeamLink(a, b);
    if (n.access_kind === "repo") return repoLink({ owner: a, repo: b });
    if (n.access_kind === "agent") return b ? orgAgentLink(a, b) : ownerLink(a);
    // Your tokens, where the decision and its reason show.
    if (n.access_kind === "token") return { name: "user-tokens" };
    // The enterprise whose own key it is.
    if (n.access_kind === "tenant_key") return { name: "enterprise", params: { enterprise: a } };
    if (isStorage(n)) return { name: "org-storage", params: { org: a } };
    return ownerLink(a);
  }
  if (isConversation(n)) return { name: "chat-conversation", params: { id: n.id } };
  if (isRelease(n)) return releaseLink(splitName(n.repository), n.release_tag ?? "");
  if (isAdvisory(n)) return advisoryLink(splitName(n.repository), n.advisory_ghsa_id ?? "");
  const r = splitName(n.repository);
  const hash = n.comment_id ? `#comment-${n.comment_id}` : n.review_id ? `#review-${n.review_id}` : n.review_comment_id ? `#rc-${n.review_comment_id}` : "";
  return n.pull_request ? pullLink(r, n.number, "", hash) : issueLink(r, n.number, hash);
}

export function icon(n: Notification): { name: IconName; cls: string; label: string } {
  if (isAccess(n)) {
    if (n.access_kind === "agent") return { name: "hubot", cls: "muted", label: "Agent access" };
    if (isStorage(n)) return { name: "stack", cls: n.event === "storage.full" ? "text-danger" : "text-attention", label: "Storage" };
    if (n.access_kind === "token") return { name: "key", cls: n.event === "access.token.approved" ? "text-success" : "text-danger", label: "Token approval" };
    if (n.access_kind === "tenant_key")
      return { name: "key", cls: n.event === "access.tenant_key.available" ? "text-success" : "text-danger", label: "Enterprise key" };
    return { name: n.access_kind === "repo" ? "repo" : n.access_kind === "team" ? "people" : "organization", cls: "muted", label: where(n) };
  }
  if (isRelease(n)) return { name: "tag", cls: "muted", label: "Release" };
  if (isAdvisory(n)) return { name: "shield", cls: n.advisory_state === "published" ? "text-danger" : "text-attention", label: "Security advisory" };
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
