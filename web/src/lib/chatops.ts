// The calls a conversation's message list makes (ChatMessages.vue): the
// same for an issue's thread, by its path, and for any conversation by its
// id (CH2). Each returns what the API answers.
import { api } from "@/api/client";
import type { ReactionContent } from "@/api/types";
import type { components } from "@/api/schema";
import { upload as uploadToRepo } from "./attachments";
import type { RepoRef } from "./links";
import { call } from "./load";
import { callSettled } from "./mutate";

type S = components["schemas"];
type ChatMessage = S["ChatMessage"];

export interface ChatOps {
  page: (q: { before?: number; after?: number; limit: number }) => Promise<S["ChatMessagePage"]>;
  post: (body: string, replyTo?: string) => Promise<ChatMessage>;
  edit: (id: string, body: string) => Promise<ChatMessage>;
  remove: (id: string) => Promise<void>;
  react: (id: string, content: ReactionContent, on: boolean) => Promise<S["Reactions"]>;
  read: (pos: number) => Promise<number>;
  /** Uploads a file and answers the Markdown that links to it; none where nothing may be attached. */
  upload?: (f: File) => Promise<string>;
}

const raw = { bodySerializer: (b: unknown) => b as BodyInit, headers: { "Content-Type": "application/octet-stream" } };

const reply = (replyTo?: string) => (replyTo ? { reply_to: replyTo } : {});

/** An issue's or pull request's thread, by its path. */
export function issueOps(repo: RepoRef, number: number): ChatOps {
  const path = { owner: repo.owner, repo: repo.repo, number };
  return {
    page: (q) => call(api.GET("/repos/{owner}/{repo}/issues/{number}/chat/messages", { params: { path, query: { render: "html", ...q } } })),
    post: (body, replyTo) =>
      call(api.POST("/repos/{owner}/{repo}/issues/{number}/chat/messages", { params: { path, query: { render: "html" } }, body: { body, ...reply(replyTo) } })),
    edit: (id, body) =>
      call(api.PATCH("/repos/{owner}/{repo}/issues/{number}/chat/messages/{message_id}", { params: { path: { ...path, message_id: id }, query: { render: "html" } }, body: { body } })),
    remove: async (id) => {
      await call(api.DELETE("/repos/{owner}/{repo}/issues/{number}/chat/messages/{message_id}", { params: { path: { ...path, message_id: id } } }));
    },
    react: (id, content, on) =>
      on
        ? call(api.POST("/repos/{owner}/{repo}/issues/{number}/chat/messages/{message_id}/reactions", { params: { path: { ...path, message_id: id } }, body: { content } }))
        : call(api.DELETE("/repos/{owner}/{repo}/issues/{number}/chat/messages/{message_id}/reactions/{content}", { params: { path: { ...path, message_id: id, content } } })),
    read: async (pos) => (await call(api.PUT("/repos/{owner}/{repo}/issues/{number}/chat/read", { params: { path }, body: { pos } }))).pos,
    // A thread's attachments are its repo's, as a comment's are.
    upload: (f) => uploadToRepo(repo, f),
  };
}

/** Any conversation, by its id. A channel's or direct conversation's attachments are its own; a thread's, its repo's, are attached from the issue. */
export function conversationOps(id: string, kind?: S["Conversation"]["kind"]): ChatOps {
  const path = { conversation_id: id };
  const upload =
    kind === "channel" || kind === "direct"
      ? async (f: File) =>
          (
            await callSettled(
              api.POST("/conversations/{conversation_id}/attachments", {
                params: { path, query: { name: (f.name || "file").slice(-255) } },
                body: f as unknown as string,
                ...raw,
              }),
            )
          ).markdown
      : undefined;
  return {
    ...(upload ? { upload } : {}),
    page: (q) => call(api.GET("/conversations/{conversation_id}/messages", { params: { path, query: { render: "html", ...q } } })),
    post: (body, replyTo) =>
      call(api.POST("/conversations/{conversation_id}/messages", { params: { path, query: { render: "html" } }, body: { body, ...reply(replyTo) } })),
    edit: (mid, body) =>
      call(api.PATCH("/conversations/{conversation_id}/messages/{message_id}", { params: { path: { ...path, message_id: mid }, query: { render: "html" } }, body: { body } })),
    remove: async (mid) => {
      await call(api.DELETE("/conversations/{conversation_id}/messages/{message_id}", { params: { path: { ...path, message_id: mid } } }));
    },
    react: (mid, content, on) =>
      on
        ? call(api.POST("/conversations/{conversation_id}/messages/{message_id}/reactions", { params: { path: { ...path, message_id: mid } }, body: { content } }))
        : call(api.DELETE("/conversations/{conversation_id}/messages/{message_id}/reactions/{content}", { params: { path: { ...path, message_id: mid, content } } })),
    read: async (pos) => (await call(api.PUT("/conversations/{conversation_id}/read", { params: { path }, body: { pos } }))).pos,
  };
}
