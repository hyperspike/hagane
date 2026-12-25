// The calls a conversation's message list makes (ChatMessages.vue): the
// same for an issue's thread, by its path, and for any conversation by its
// id (CH2). Each returns what the API answers.
import { api } from "@/api/client";
import type { ReactionContent } from "@/api/types";
import type { components } from "@/api/schema";
import type { RepoRef } from "./links";
import { call } from "./load";

type S = components["schemas"];
type ChatMessage = S["ChatMessage"];

export interface ChatOps {
  page: (q: { before?: number; after?: number; limit: number }) => Promise<S["ChatMessagePage"]>;
  post: (body: string, replyTo?: string) => Promise<ChatMessage>;
  edit: (id: string, body: string) => Promise<ChatMessage>;
  remove: (id: string) => Promise<void>;
  react: (id: string, content: ReactionContent, on: boolean) => Promise<S["Reactions"]>;
  read: (pos: number) => Promise<number>;
}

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
  };
}

/** Any conversation, by its id. */
export function conversationOps(id: string): ChatOps {
  const path = { conversation_id: id };
  return {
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
