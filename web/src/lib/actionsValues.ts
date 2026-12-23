// A repo's or an org's Actions secrets and variables; the panel is the same.
import { api } from "@/api/client";
import { call } from "@/lib/load";
import { done } from "@/lib/mutate";
import type { components } from "@/api/schema";

type Secret = components["schemas"]["ActionsSecret"];
type Variable = components["schemas"]["ActionsVariable"];
export interface ValuesScope {
  /** "repository" or "organization". */
  noun: string;
  secrets: () => Promise<Secret[]>;
  variables: () => Promise<Variable[]>;
  putSecret: (name: string, value: string) => Promise<void>;
  putVariable: (name: string, value: string) => Promise<void>;
  deleteSecret: (name: string) => Promise<void>;
  deleteVariable: (name: string) => Promise<void>;
}

/** What a name may be: letters, digits and _, not starting with a digit. */
export const NAME = /^[A-Za-z_][A-Za-z0-9_]{0,254}$/;

export function repoValues(owner: string, repo: string): ValuesScope {
  const p = { owner, repo };
  return {
    noun: "repository",
    secrets: async () => (await call(api.GET("/repos/{owner}/{repo}/actions/secrets", { params: { path: p } }))).items,
    variables: async () => (await call(api.GET("/repos/{owner}/{repo}/actions/variables", { params: { path: p } }))).items,
    putSecret: (name, value) => done(api.PUT("/repos/{owner}/{repo}/actions/secrets/{name}", { params: { path: { ...p, name } }, body: { value } })),
    putVariable: (name, value) => done(api.PUT("/repos/{owner}/{repo}/actions/variables/{name}", { params: { path: { ...p, name } }, body: { value } })),
    deleteSecret: (name) => done(api.DELETE("/repos/{owner}/{repo}/actions/secrets/{name}", { params: { path: { ...p, name } } })),
    deleteVariable: (name) => done(api.DELETE("/repos/{owner}/{repo}/actions/variables/{name}", { params: { path: { ...p, name } } })),
  };
}

export function orgValues(org: string): ValuesScope {
  return {
    noun: "organization",
    secrets: async () => (await call(api.GET("/orgs/{org}/actions/secrets", { params: { path: { org } } }))).items,
    variables: async () => (await call(api.GET("/orgs/{org}/actions/variables", { params: { path: { org } } }))).items,
    putSecret: (name, value) => done(api.PUT("/orgs/{org}/actions/secrets/{name}", { params: { path: { org, name } }, body: { value } })),
    putVariable: (name, value) => done(api.PUT("/orgs/{org}/actions/variables/{name}", { params: { path: { org, name } }, body: { value } })),
    deleteSecret: (name) => done(api.DELETE("/orgs/{org}/actions/secrets/{name}", { params: { path: { org, name } } })),
    deleteVariable: (name) => done(api.DELETE("/orgs/{org}/actions/variables/{name}", { params: { path: { org, name } } })),
  };
}

export function environmentValues(owner: string, repo: string, environment: string): ValuesScope {
  const p = { owner, repo, environment };
  return {
    noun: "environment",
    secrets: async () => (await call(api.GET("/repos/{owner}/{repo}/environments/{environment}/secrets", { params: { path: p } }))).items,
    variables: async () => (await call(api.GET("/repos/{owner}/{repo}/environments/{environment}/variables", { params: { path: p } }))).items,
    putSecret: (name, value) => done(api.PUT("/repos/{owner}/{repo}/environments/{environment}/secrets/{name}", { params: { path: { ...p, name } }, body: { value } })),
    putVariable: (name, value) => done(api.PUT("/repos/{owner}/{repo}/environments/{environment}/variables/{name}", { params: { path: { ...p, name } }, body: { value } })),
    deleteSecret: (name) => done(api.DELETE("/repos/{owner}/{repo}/environments/{environment}/secrets/{name}", { params: { path: { ...p, name } } })),
    deleteVariable: (name) => done(api.DELETE("/repos/{owner}/{repo}/environments/{environment}/variables/{name}", { params: { path: { ...p, name } } })),
  };
}
