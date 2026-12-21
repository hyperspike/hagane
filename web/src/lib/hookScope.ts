// Webhooks belong to a repo or to an org; the pages are the same. A scope
// names whose they are: the API calls and the links between the pages.
import type { RouteLocationRaw } from "vue-router";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import { call } from "@/lib/load";
import { done } from "@/lib/mutate";
import type { RepoRef } from "@/lib/links";

type S = components["schemas"];
type Page<T> = { items: T[]; next_cursor?: string | null };
const q = (cursor?: string, limit = 50) => ({ limit, ...(cursor ? { cursor } : {}) });

export interface HookScope {
  /** "repo" or "organization", for the words on the page. */
  noun: string;
  list: (cursor?: string) => Promise<Page<S["Webhook"]>>;
  get: (id: string) => Promise<S["Webhook"]>;
  create: (body: S["CreateWebhook"]) => Promise<S["Webhook"]>;
  update: (id: string, body: S["UpdateWebhook"]) => Promise<S["Webhook"]>;
  remove: (id: string) => Promise<void>;
  deliveries: (id: string, cursor?: string) => Promise<Page<S["WebhookDelivery"]>>;
  redeliver: (id: string, delivery: string) => Promise<S["WebhookDelivery"]>;
  listLink: RouteLocationRaw;
  hookLink: (id?: string) => RouteLocationRaw;
}

export function repoHooks(r: RepoRef): HookScope {
  const p = (hook_id: string) => ({ ...r, hook_id });
  return {
    noun: "repo",
    list: (c) => call(api.GET("/repos/{owner}/{repo}/hooks", { params: { path: r, query: q(c) } })),
    get: (id) => call(api.GET("/repos/{owner}/{repo}/hooks/{hook_id}", { params: { path: p(id) } })),
    create: (body) => call(api.POST("/repos/{owner}/{repo}/hooks", { params: { path: r }, body })),
    update: (id, body) => call(api.PATCH("/repos/{owner}/{repo}/hooks/{hook_id}", { params: { path: p(id) }, body })),
    remove: (id) => done(api.DELETE("/repos/{owner}/{repo}/hooks/{hook_id}", { params: { path: p(id) } })),
    deliveries: (id, c) => call(api.GET("/repos/{owner}/{repo}/hooks/{hook_id}/deliveries", { params: { path: p(id), query: q(c, 30) } })),
    redeliver: (id, d) => call(api.POST("/repos/{owner}/{repo}/hooks/{hook_id}/deliveries/{delivery_id}/redeliver", { params: { path: { ...p(id), delivery_id: d } } })),
    listLink: { name: "settings-hooks", params: { owner: r.owner, repo: r.repo } },
    hookLink: (id) => (id ? { name: "settings-hook", params: { owner: r.owner, repo: r.repo, id } } : { name: "settings-hook-new", params: { owner: r.owner, repo: r.repo } }),
  };
}

export function orgHooks(org: string): HookScope {
  const p = (hook_id: string) => ({ org, hook_id });
  return {
    noun: "organization",
    list: (c) => call(api.GET("/orgs/{org}/hooks", { params: { path: { org }, query: q(c) } })),
    get: (id) => call(api.GET("/orgs/{org}/hooks/{hook_id}", { params: { path: p(id) } })),
    create: (body) => call(api.POST("/orgs/{org}/hooks", { params: { path: { org } }, body })),
    update: (id, body) => call(api.PATCH("/orgs/{org}/hooks/{hook_id}", { params: { path: p(id) }, body })),
    remove: (id) => done(api.DELETE("/orgs/{org}/hooks/{hook_id}", { params: { path: p(id) } })),
    deliveries: (id, c) => call(api.GET("/orgs/{org}/hooks/{hook_id}/deliveries", { params: { path: p(id), query: q(c, 30) } })),
    redeliver: (id, d) => call(api.POST("/orgs/{org}/hooks/{hook_id}/deliveries/{delivery_id}/redeliver", { params: { path: { ...p(id), delivery_id: d } } })),
    listLink: { name: "org-hooks", params: { org } },
    hookLink: (id) => (id ? { name: "org-hook", params: { org, id } } : { name: "org-hook-new", params: { org } }),
  };
}
