// Channels in the chat list and on a channel's page (CH2): what a name
// becomes, what a conversation is called, and what the list adds up to.
// Apart from the pages, so node's tests can load it.
import type { components } from "../api/schema";

type Conversation = components["schemas"]["Conversation"];

/** A channel name as the API takes it: lower case, - for spaces, at most 80. */
export function channelSlug(s: string): string {
  return s
    .trim()
    .toLowerCase()
    .replace(/\s+/g, "-")
    .replace(/[^a-z0-9_-]/g, "")
    .replace(/^[-_]+/, "")
    .slice(0, 80);
}

/** Whether name is one the API takes. */
export function validChannel(name: string): boolean {
  return /^[a-z0-9][a-z0-9_-]{0,79}$/.test(name);
}

/**
 * What a conversation is called in a list: a channel #name, with its org
 * and team; a direct conversation (CH3) by the others in it, me being you
 * (you alone, once they all left).
 */
export function conversationTitle(
  c: Pick<Conversation, "kind" | "name" | "org" | "team" | "repository" | "issue_number" | "agent_task_number" | "people">,
  me?: string,
): string {
  if (c.kind === "thread") return `${c.repository ?? ""}#${c.issue_number ?? ""}`;
  if (c.kind === "task") return `${c.repository ?? ""} task ${c.agent_task_number ?? ""}`;
  if (c.kind === "channel") return `${c.org ?? ""}${c.team ? `/${c.team}` : ""} #${c.name}`;
  const people = (c.people ?? []).map((p) => p.login);
  const others = people.filter((l) => l !== me);
  return others.join(", ") || people.join(", ") || c.name || "Direct conversation";
}

/** All unread messages of a list. */
export function totalUnread(list: Pick<Conversation, "unread">[]): number {
  return list.reduce((n, c) => n + Math.max(c.unread, 0), 0);
}
