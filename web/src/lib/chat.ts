// Chat (docs/design/chat.md): your settings, the socket that follows
// conversations (/api/ui/sync), and how a thread's messages merge as they
// arrive. Writes go over REST; the socket only tells.
import { ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import { call } from "./load";

export { mergeMessage, parseLogins, sendsOn } from "./chatlist";

type S = components["schemas"];
export type ChatMessage = S["ChatMessage"];
export type ChatEvent = S["ChatEvent"];
export type ChatSettings = S["ChatSettings"];
export type Conversation = S["Conversation"];
export type DirectInvitation = S["DirectInvitation"];

/** Your chat settings, once loaded (undefined until then). */
export const chatSettings = ref<ChatSettings | undefined>();

export async function loadChatSettings(): Promise<ChatSettings> {
  if (!chatSettings.value) chatSettings.value = await call(api.GET("/user/chat/settings"));
  return chatSettings.value;
}

/** What else a socket hears: your inbox, and projects (LD1). */
export interface FollowMore {
  onInbox?: () => void;
  projects?: string[];
  onProject?: () => void;
  /** Each time the socket opens, the first time included. */
  onOpen?: () => void;
}

/** Following conversations over the socket. */
export interface Follow {
  close: () => void;
}

type Listener = (e: ChatEvent) => void;

/**
 * follow sends each event of convs to on, over one socket, until closed.
 * A dropped socket reconnects after a pause that grows to half a minute,
 * following on from the last cursor, so nothing written meanwhile is lost.
 * Every socket also hears when your inbox changes (onInbox): it carries no
 * cursor, so it never moves the conversations' place.
 */
export function follow(convs: string[], on: Listener, onError?: (code: string) => void, more: FollowMore = {}): Follow {
  let ws: WebSocket | undefined;
  let cursor = "";
  let closed = false;
  let wait = 1000;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const open = () => {
    if (closed) return;
    const url = `${location.protocol === "https:" ? "wss" : "ws"}://${location.host}/api/ui/sync`;
    ws = new WebSocket(url);
    ws.onopen = () => {
      wait = 1000;
      more.onOpen?.();
      ws?.send(JSON.stringify({ type: "follow", conversations: convs, cursor, projects: more.projects ?? [] }));
    };
    ws.onmessage = (m) => {
      const e = JSON.parse(String(m.data)) as ChatEvent | { type: "error"; code: string } | { type: "inbox" } | { type: "project" };
      if (e.type === "inbox") {
        more.onInbox?.();
        return;
      }
      if (e.type === "project") {
        more.onProject?.();
        return;
      }
      if (e.type === "error") {
        onError?.((e as { code: string }).code);
        return;
      }
      const ev = e as ChatEvent;
      cursor = ev.cursor;
      if (ev.type !== "keepalive") on(ev);
    };
    ws.onclose = () => {
      if (closed) return;
      timer = setTimeout(open, wait);
      wait = Math.min(wait * 2, 30_000);
    };
  };
  open();
  return {
    close() {
      closed = true;
      if (timer) clearTimeout(timer);
      ws?.close();
    },
  };
}

/** followInbox calls on whenever your inbox changes, until closed. */
export function followInbox(on: () => void): Follow {
  return follow([], () => {}, undefined, { onInbox: on });
}

/**
 * followProjects calls on whenever one of projects, or an issue on one,
 * changes (LD1), until closed. It says nothing of what changed: read it
 * again. A reconnect calls on too, since changes meanwhile weren't heard.
 */
export function followProjects(projects: string[], on: () => void, onError?: (code: string) => void): Follow {
  let first = true;
  return follow([], () => {}, onError, {
    projects,
    onProject: on,
    onOpen: () => {
      if (!first) on();
      first = false;
    },
  });
}
