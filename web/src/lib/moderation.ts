// Abuse reports, hidden comments, org blocks and impersonation
// (docs/design/impersonation-and-abuse.md): the words for them, and where
// a report's target lives.
import { ref } from "vue";
import type { RouteLocationRaw } from "vue-router";
import type { components } from "@/api/schema";
import { issueLink, ownerLink, repoLink } from "./links.ts";
import { splitName } from "./refs.ts";

type S = components["schemas"];
export type AbuseReport = S["AbuseReport"];
export type AbuseTarget = S["AbuseTarget"];
export type AbuseCategory = S["AbuseCategory"];
export type AbuseAction = S["AbuseAction"];
export type HiddenReason = S["HiddenReason"];
export type Impersonation = S["Impersonation"];

/** Bumped when a report is decided or escalated, for lists to load again. */
export const reportsChanged = ref(0);

/** The categories, in the order offered, with what each means. */
export const CATEGORIES: { value: AbuseCategory; label: string; hint: string }[] = [
  { value: "spam", label: "Spam", hint: "Advertising, link farming, or posts made in bulk." },
  { value: "abuse", label: "Harassment or abuse", hint: "Attacks on a person, threats, or hate." },
  { value: "off_topic", label: "Off-topic", hint: "Nothing to do with the conversation." },
  { value: "malware", label: "Malware", hint: "Code or links that harm whoever runs or follows them." },
  { value: "sensitive_data", label: "Sensitive data", hint: "Someone's private information, or a secret." },
  { value: "copyright", label: "Copyright", hint: "Someone else's work, posted without their leave." },
  { value: "tos", label: "Against the terms", hint: "Breaks this forge's terms of use some other way." },
  { value: "other", label: "Something else", hint: "Say what's wrong below." },
];

export const categoryLabel = (c: AbuseCategory): string => CATEGORIES.find((x) => x.value === c)?.label ?? c;

/** Where a report goes, as the reporter's form says it before sending. */
export function routeOf(kind: AbuseTarget["kind"], c: AbuseCategory): "maintainers" | "admins" {
  return (kind === "issue" || kind === "comment") && (c === "abuse" || c === "off_topic" || c === "other") ? "maintainers" : "admins";
}

export const ROUTE_WORDS: Record<"maintainers" | "admins", string> = {
  maintainers: "the repository's maintainers",
  admins: "the enterprise's admins",
};

/** What a decider may do to a report's target, by who decides it. */
export function actionsFor(r: Pick<AbuseReport, "target" | "subject">, admin: boolean): AbuseAction[] {
  const k = r.target.kind;
  const thread = k === "issue" || k === "comment";
  const out: AbuseAction[] = ["none"];
  if (k === "comment") out.push("hide");
  if (thread) out.push("lock");
  // Blocking is from the org the content is in; the server refuses a user's repo.
  if (thread && r.target.repo) out.push("block");
  if (admin && r.subject) out.push("suspend");
  return out;
}

export const ACTION_WORDS: Record<AbuseAction, string> = {
  none: "Nothing else",
  hide: "Hide the comment",
  lock: "Lock the conversation",
  block: "Block the author from the organization",
  suspend: "Suspend the author",
};

/** What was done, after the fact. */
export const ACTION_DONE: Record<AbuseAction, string> = {
  none: "",
  hide: "hid the comment",
  lock: "locked the conversation",
  block: "blocked the author",
  suspend: "suspended the author",
};

/** A report's target, as a link: the thread, comment, person or repo. */
export function targetLink(t: AbuseReport["target"]): RouteLocationRaw | null {
  if ((t.kind === "issue" || t.kind === "comment") && t.repo && t.number) {
    return issueLink(splitName(t.repo), t.number, t.kind === "comment" && t.comment_id ? `#comment-${t.comment_id}` : "");
  }
  if (t.kind === "repo" && t.repo) return repoLink(splitName(t.repo));
  if (t.kind === "user" && t.login) return ownerLink(t.login);
  return null;
}

export const HIDDEN_REASONS: { value: HiddenReason; label: string }[] = [
  { value: "spam", label: "Spam" },
  { value: "abuse", label: "Abuse" },
  { value: "off_topic", label: "Off-topic" },
  { value: "outdated", label: "Outdated" },
  { value: "duplicate", label: "Duplicate" },
  { value: "resolved", label: "Resolved" },
];

/** "as spam", "as off-topic". */
export const hiddenAs = (r: HiddenReason): string => `as ${(HIDDEN_REASONS.find((x) => x.value === r)?.label ?? r).toLowerCase()}`;

/** The lengths an impersonation may last, in minutes; at most an hour. */
export const IMPERSONATION_LENGTHS = [15, 30, 60];

/** At least this long, said in the audit log and to the person. */
export const MIN_IMPERSONATION_REASON = 20;
