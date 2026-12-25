// How a chat thread's messages merge as they arrive, and what Enter does
// in its composer: apart from chat.ts, so node's tests can load them.
import type { components } from "../api/schema";

type ChatMessage = components["schemas"]["ChatMessage"];

/** list with m in its place by pos: a newer copy of a message replaces it. */
export function mergeMessage(list: ChatMessage[], m: ChatMessage): ChatMessage[] {
  const out = list.filter((x) => x.id !== m.id);
  const at = out.findIndex((x) => x.pos > m.pos);
  if (at < 0) out.push(m);
  else out.splice(at, 0, m);
  return out;
}

/** What Enter does in the composer: send, or a new line (Ctrl or Cmd+Enter always sends; Shift+Enter never does). */
export function sendsOn(e: { key: string; shiftKey: boolean; ctrlKey: boolean; metaKey: boolean; isComposing?: boolean }, enterSends: boolean): boolean {
  if (e.key !== "Enter" || e.shiftKey || e.isComposing) return false;
  return e.ctrlKey || e.metaKey || enterSends;
}

/** The logins a "New message" box names: split on commas and spaces, without @, each once. */
export function parseLogins(text: string): string[] {
  const out: string[] = [];
  for (const raw of text.split(/[\s,]+/)) {
    const l = raw.replace(/^@/, "").trim();
    if (l && !out.includes(l)) out.push(l);
  }
  return out;
}
