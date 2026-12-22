// Rulesets belong to a repo or an org (or the enterprise); the pages are
// the same. A scope names whose they are: the API calls and the links.
import type { RouteLocationRaw } from "vue-router";
import { api } from "@/api/client";
import type { CreateRuleset, Ruleset } from "@/api/types";
import { call } from "@/lib/load";
import { done } from "@/lib/mutate";
import type { RepoRef } from "@/lib/links";

type Page<T> = { items: T[]; next_cursor?: string | null };
const q = (cursor?: string) => ({ limit: 50, ...(cursor ? { cursor } : {}) });

export interface RulesetScope {
  /** An org's or the enterprise's: its rulesets pick repositories. */
  org: boolean;
  /** Whose repositories: "organization" or "enterprise". */
  noun?: string;
  /** A repo's, to check a branch's rules from every level. */
  repo?: RepoRef;
  list: (cursor?: string) => Promise<Page<Ruleset>>;
  get: (id: string) => Promise<Ruleset>;
  create: (body: CreateRuleset) => Promise<Ruleset>;
  update: (id: string, body: Partial<CreateRuleset>) => Promise<Ruleset>;
  remove: (id: string) => Promise<void>;
  listLink: RouteLocationRaw;
  link: (id?: string) => RouteLocationRaw;
}

export function repoRulesets(r: RepoRef): RulesetScope {
  const p = (ruleset_id: string) => ({ ...r, ruleset_id });
  return {
    org: false,
    repo: r,
    list: (c) => call(api.GET("/repos/{owner}/{repo}/rulesets", { params: { path: r, query: q(c) } })),
    get: (id) => call(api.GET("/repos/{owner}/{repo}/rulesets/{ruleset_id}", { params: { path: p(id) } })),
    create: (body) => call(api.POST("/repos/{owner}/{repo}/rulesets", { params: { path: r }, body })),
    update: (id, body) => call(api.PATCH("/repos/{owner}/{repo}/rulesets/{ruleset_id}", { params: { path: p(id) }, body })),
    remove: (id) => done(api.DELETE("/repos/{owner}/{repo}/rulesets/{ruleset_id}", { params: { path: p(id) } })),
    listLink: { name: "settings-rules", params: { owner: r.owner, repo: r.repo } },
    link: (id) => (id ? { name: "settings-rule", params: { owner: r.owner, repo: r.repo, id } } : { name: "settings-rule-new", params: { owner: r.owner, repo: r.repo } }),
  };
}

export function orgRulesets(org: string): RulesetScope {
  const p = (ruleset_id: string) => ({ org, ruleset_id });
  return {
    org: true,
    list: (c) => call(api.GET("/orgs/{org}/rulesets", { params: { path: { org }, query: q(c) } })),
    get: (id) => call(api.GET("/orgs/{org}/rulesets/{ruleset_id}", { params: { path: p(id) } })),
    create: (body) => call(api.POST("/orgs/{org}/rulesets", { params: { path: { org } }, body })),
    update: (id, body) => call(api.PATCH("/orgs/{org}/rulesets/{ruleset_id}", { params: { path: p(id) }, body })),
    remove: (id) => done(api.DELETE("/orgs/{org}/rulesets/{ruleset_id}", { params: { path: p(id) } })),
    listLink: { name: "org-rules", params: { org } },
    link: (id) => (id ? { name: "org-rule", params: { org, id } } : { name: "org-rule-new", params: { org } }),
  };
}

export function enterpriseRulesets(enterprise: string): RulesetScope {
  const p = (ruleset_id: string) => ({ enterprise, ruleset_id });
  return {
    org: true,
    noun: "enterprise",
    list: (c) => call(api.GET("/enterprises/{enterprise}/rulesets", { params: { path: { enterprise }, query: q(c) } })),
    get: (id) => call(api.GET("/enterprises/{enterprise}/rulesets/{ruleset_id}", { params: { path: p(id) } })),
    create: (body) => call(api.POST("/enterprises/{enterprise}/rulesets", { params: { path: { enterprise } }, body })),
    update: (id, body) => call(api.PATCH("/enterprises/{enterprise}/rulesets/{ruleset_id}", { params: { path: p(id) }, body })),
    remove: (id) => done(api.DELETE("/enterprises/{enterprise}/rulesets/{ruleset_id}", { params: { path: p(id) } })),
    listLink: { name: "enterprise-rules", params: { enterprise } },
    link: (id) => (id ? { name: "enterprise-rule", params: { enterprise, id } } : { name: "enterprise-rule-new", params: { enterprise } }),
  };
}
