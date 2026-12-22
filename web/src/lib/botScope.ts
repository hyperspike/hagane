// Bots belong to an org or to the enterprise; the pages are the same.
import type { RouteLocationRaw } from "vue-router";
import { api } from "@/api/client";
import type { CreateWorkloadToken } from "@/api/types";
import type { components } from "@/api/schema";
import { call } from "@/lib/load";
import { done } from "@/lib/mutate";
import { orgBotLink, orgSettingsLink } from "@/lib/links";

type S = components["schemas"];
type Page<T> = { items: T[]; next_cursor?: string | null };
const q = (cursor?: string) => ({ limit: 50, ...(cursor ? { cursor } : {}) });

export interface BotTokens {
  list: () => Promise<Page<S["WorkloadToken"]>>;
  mint: (body: CreateWorkloadToken) => Promise<S["NewWorkloadToken"]>;
  revoke: (token_id: string) => Promise<void>;
}
export interface BotScope {
  key: string;
  /** What the list says about its bots. */
  intro: string;
  /** How one gets access. */
  access: string;
  list: (cursor?: string) => Promise<Page<S["Bot"]>>;
  create: (body: S["CreateBot"]) => Promise<S["Bot"]>;
  get: (login: string) => Promise<S["Bot"]>;
  update: (login: string, body: S["UpdateBot"]) => Promise<S["Bot"]>;
  remove: (login: string) => Promise<void>;
  tokens: (login: string) => BotTokens;
  listLink: RouteLocationRaw;
  link: (login: string) => RouteLocationRaw;
}

export function orgBots(org: string): BotScope {
  const p = (login: string) => ({ org, login });
  return {
    key: org,
    intro: "Service identities for CI and other automation. Each is a member of the organization; give it access through teams or as a collaborator.",
    access: "Give it access by adding it to a team, or as a collaborator on a repository.",
    list: (c) => call(api.GET("/orgs/{org}/bots", { params: { path: { org }, query: q(c) } })),
    create: (body) => call(api.POST("/orgs/{org}/bots", { params: { path: { org } }, body })),
    get: (login) => call(api.GET("/orgs/{org}/bots/{login}", { params: { path: p(login) } })),
    update: (login, body) => call(api.PATCH("/orgs/{org}/bots/{login}", { params: { path: p(login) }, body })),
    remove: (login) => done(api.DELETE("/orgs/{org}/bots/{login}", { params: { path: p(login) } })),
    tokens: (login) => ({
      list: () => call(api.GET("/orgs/{org}/bots/{login}/tokens", { params: { path: p(login) } })),
      mint: (body) => call(api.POST("/orgs/{org}/bots/{login}/tokens", { params: { path: p(login) }, body })),
      revoke: (token_id) => done(api.DELETE("/orgs/{org}/bots/{login}/tokens/{token_id}", { params: { path: { ...p(login), token_id } } })),
    }),
    listLink: orgSettingsLink(org, "bots"),
    link: (login) => orgBotLink(org, login),
  };
}

export function enterpriseBots(enterprise: string): BotScope {
  const p = (login: string) => ({ enterprise, login });
  return {
    key: `enterprise:${enterprise}`,
    intro: "The enterprise's own service identities, for automation across organizations. An organization's owners add one to their organization; then it gets access as members do.",
    access: "An organization's owners add it to their organization; then give it access there, through teams or as a collaborator.",
    list: (c) => call(api.GET("/enterprises/{enterprise}/bots", { params: { path: { enterprise }, query: q(c) } })),
    create: (body) => call(api.POST("/enterprises/{enterprise}/bots", { params: { path: { enterprise } }, body })),
    get: (login) => call(api.GET("/enterprises/{enterprise}/bots/{login}", { params: { path: p(login) } })),
    update: (login, body) => call(api.PATCH("/enterprises/{enterprise}/bots/{login}", { params: { path: p(login) }, body })),
    remove: (login) => done(api.DELETE("/enterprises/{enterprise}/bots/{login}", { params: { path: p(login) } })),
    tokens: (login) => ({
      list: () => call(api.GET("/enterprises/{enterprise}/bots/{login}/tokens", { params: { path: p(login) } })),
      mint: (body) => call(api.POST("/enterprises/{enterprise}/bots/{login}/tokens", { params: { path: p(login) }, body })),
      revoke: (token_id) => done(api.DELETE("/enterprises/{enterprise}/bots/{login}/tokens/{token_id}", { params: { path: { ...p(login), token_id } } })),
    }),
    listLink: { name: "enterprise-bots", params: { enterprise } },
    link: (login) => ({ name: "enterprise-bot", params: { enterprise, login } }),
  };
}
