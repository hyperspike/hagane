// Actions runners belong to a repo or an org; the page is the same.
import { api } from "@/api/client";
import type { CreateRunnerToken, Runner, RunnerScaleSet, RunnerToken } from "@/api/types";
import { call } from "@/lib/load";
import { done } from "@/lib/mutate";
import type { RepoRef } from "@/lib/links";

type Page<T> = { items: T[]; next_cursor?: string | null };
const q = (cursor?: string) => ({ limit: 100, ...(cursor ? { cursor } : {}) });

export interface RunnerScope {
  scope: "repo" | "org";
  list: (cursor?: string) => Promise<Page<Runner>>;
  token: (body: CreateRunnerToken) => Promise<RunnerToken>;
  remove: (id: number) => Promise<void>;
  /** The scale sets scalers registered here (registerOrgRunnerScaleSet). */
  scaleSets: () => Promise<{ items: RunnerScaleSet[] }>;
  removeScaleSet: (id: number) => Promise<void>;
}

export const repoRunners = (r: RepoRef): RunnerScope => ({
  scope: "repo",
  list: (c) => call(api.GET("/repos/{owner}/{repo}/actions/runners", { params: { path: r, query: q(c) } })),
  token: (body) => call(api.POST("/repos/{owner}/{repo}/actions/runners/registration-token", { params: { path: r }, body })),
  remove: (runner_id) => done(api.DELETE("/repos/{owner}/{repo}/actions/runners/{runner_id}", { params: { path: { ...r, runner_id } } })),
  scaleSets: () => call(api.GET("/repos/{owner}/{repo}/actions/runner-scale-sets", { params: { path: r } })),
  removeScaleSet: (scale_set_id) =>
    done(api.DELETE("/repos/{owner}/{repo}/actions/runner-scale-sets/{scale_set_id}", { params: { path: { ...r, scale_set_id } } })),
});

export const orgRunners = (org: string): RunnerScope => ({
  scope: "org",
  list: (c) => call(api.GET("/orgs/{org}/actions/runners", { params: { path: { org }, query: q(c) } })),
  token: (body) => call(api.POST("/orgs/{org}/actions/runners/registration-token", { params: { path: { org } }, body })),
  remove: (runner_id) => done(api.DELETE("/orgs/{org}/actions/runners/{runner_id}", { params: { path: { org, runner_id } } })),
  scaleSets: () => call(api.GET("/orgs/{org}/actions/runner-scale-sets", { params: { path: { org } } })),
  removeScaleSet: (scale_set_id) =>
    done(api.DELETE("/orgs/{org}/actions/runner-scale-sets/{scale_set_id}", { params: { path: { org, scale_set_id } } })),
});

/** The commands that register a runner with a token, for each runner. */
export function registerCommands(origin: string, token: string): { runner: string; command: string }[] {
  return [
    { runner: "forgejo-runner", command: `forgejo-runner register --no-interactive --instance ${origin} --token ${token}` },
    { runner: "gitea-runner (act_runner)", command: `act_runner register --no-interactive --instance ${origin} --token ${token}` },
  ];
}
