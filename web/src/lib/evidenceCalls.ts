// The calls the issue and pull request pages make for evidence (A1's API).
// A pull request's go to its own path, so its permissions apply (decision
// 1); the two paths take and answer the same.
import { api } from "@/api/client";
import type { IssueArtifact, IssueArtifactType } from "@/api/types";
import type { RepoRef } from "./links";
import { call, useLoad, type Loaded } from "./load";
import { callSettled, done } from "./mutate";
import type { Thread } from "./thread";

export type At = RepoRef & { number: number };
const html = "html" as const;

/** Every piece of evidence (at most 100 an issue), whatever commit its latest version names. */
export async function listEvidence(at: At, pull: boolean): Promise<IssueArtifact[]> {
  const params = { path: at, query: { commit_oid: "all", limit: 100 } };
  const r = pull
    ? await call(api.GET("/repos/{owner}/{repo}/pulls/{number}/artifacts", { params }))
    : await call(api.GET("/repos/{owner}/{repo}/issues/{number}/artifacts", { params }));
  return r.items;
}

/** A piece of evidence and its versions, newest first. */
export function getEvidence(at: At, pull: boolean, artifact: number, cursor?: string) {
  const params = { path: { ...at, artifact: String(artifact) }, query: { limit: 100, ...(cursor ? { cursor } : {}) } };
  return pull
    ? call(api.GET("/repos/{owner}/{repo}/pulls/{number}/artifacts/{artifact}", { params }))
    : call(api.GET("/repos/{owner}/{repo}/issues/{number}/artifacts/{artifact}", { params }));
}

/** One version, with its body, rendered when it is Markdown. */
export function getVersion(at: At, pull: boolean, artifact: number, version: number) {
  const params = { path: { ...at, artifact: String(artifact), version }, query: { render: html } };
  return pull
    ? call(api.GET("/repos/{owner}/{repo}/pulls/{number}/artifacts/{artifact}/versions/{version}", { params }))
    : call(api.GET("/repos/{owner}/{repo}/issues/{number}/artifacts/{artifact}/versions/{version}", { params }));
}

export interface NewEvidence {
  type: IssueArtifactType;
  name: string;
  description: string;
  body: string;
  url: string;
  commit_oid: string;
}

/** Only what the type takes: a body or a URL, and the rest when set. */
function content(e: Pick<NewEvidence, "type" | "body" | "url" | "commit_oid">) {
  return {
    ...(e.type === "link" ? { url: e.url.trim() } : { body: e.body }),
    ...(e.commit_oid.trim() ? { commit_oid: e.commit_oid.trim() } : {}),
  };
}

export function createEvidence(at: At, pull: boolean, e: NewEvidence): Promise<IssueArtifact> {
  const body = { type: e.type, name: e.name.trim(), ...(e.description.trim() ? { description: e.description.trim() } : {}), ...content(e) };
  return pull
    ? callSettled(api.POST("/repos/{owner}/{repo}/pulls/{number}/artifacts", { params: { path: at }, body }))
    : callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/artifacts", { params: { path: at }, body }));
}

/**
 * A new version of a, by its name, if a's latest is still the one the
 * page shows (If-Match): else a 412, and nothing is written.
 */
export function publishVersion(at: At, pull: boolean, a: IssueArtifact, e: Pick<NewEvidence, "body" | "url" | "commit_oid">): Promise<IssueArtifact> {
  const params = { path: { ...at, artifact: a.name }, header: { "If-Match": `"${a.version}"` } };
  const body = content({ ...e, type: a.type });
  return pull
    ? callSettled(api.PUT("/repos/{owner}/{repo}/pulls/{number}/artifacts/{artifact}", { params, body }))
    : callSettled(api.PUT("/repos/{owner}/{repo}/issues/{number}/artifacts/{artifact}", { params, body }));
}

/** Changes only the description: no new version. */
export function describeEvidence(at: At, pull: boolean, artifact: number, description: string): Promise<IssueArtifact> {
  const params = { path: { ...at, artifact: String(artifact) } };
  const body = { description: description.trim() };
  return pull
    ? callSettled(api.PATCH("/repos/{owner}/{repo}/pulls/{number}/artifacts/{artifact}", { params, body }))
    : callSettled(api.PATCH("/repos/{owner}/{repo}/issues/{number}/artifacts/{artifact}", { params, body }));
}

/** Writes version again, as the newest. */
export function restoreVersion(at: At, pull: boolean, artifact: number, version: number): Promise<IssueArtifact> {
  const params = { path: { ...at, artifact: String(artifact), version } };
  return pull
    ? callSettled(api.POST("/repos/{owner}/{repo}/pulls/{number}/artifacts/{artifact}/versions/{version}/restore", { params }))
    : callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/artifacts/{artifact}/versions/{version}/restore", { params }));
}

export function deleteEvidence(at: At, pull: boolean, artifact: number): Promise<void> {
  const params = { path: { ...at, artifact: String(artifact) } };
  return pull
    ? done(api.DELETE("/repos/{owner}/{repo}/pulls/{number}/artifacts/{artifact}", { params }))
    : done(api.DELETE("/repos/{owner}/{repo}/issues/{number}/artifacts/{artifact}", { params }));
}

/**
 * The page's evidence, read with the thread and again after each of its
 * writes, so the timeline's entries and the list agree. A failure to read
 * it again keeps what was shown.
 */
export function useEvidence(t: Thread, pull: boolean): Loaded<IssueArtifact[]> {
  const list = useLoad(
    () => `${t.at.owner}/${t.at.repo}#${t.at.number}`,
    () => listEvidence(t.at, pull),
  );
  t.also.push(async () => {
    try {
      list.data = await listEvidence(t.at, pull);
    } catch {
      // Shown as it was.
    }
  });
  return list;
}
