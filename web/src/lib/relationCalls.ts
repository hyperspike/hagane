// The calls the issue page makes for sub-issues and links (PL1).
import { api } from "@/api/client";
import type { Issue, RelatedIssue } from "@/api/types";
import type { RepoRef } from "./links";
import { call } from "./load";
import { callSettled, done } from "./mutate";
import { splitName } from "./refs";
import type { LinkKind, Named } from "./relations";

type At = RepoRef & { number: number };

export const listSubIssues = (at: At) => call(api.GET("/repos/{owner}/{repo}/issues/{number}/sub_issues", { params: { path: at } })).then((r) => r.items);

export const addSubIssue = (at: At, n: Named, replace = false) =>
  callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/sub_issues", { params: { path: at }, body: { ...n, ...(replace ? { replace_parent: true } : {}) } }));

export const removeSubIssue = (at: At, child: RelatedIssue) =>
  callSettled(api.DELETE("/repos/{owner}/{repo}/issues/{number}/sub_issue", { params: { path: at }, body: { sub_issue_id: child.id } }));

/** Moves child just before another, or to the end. */
export const moveSubIssue = (at: At, child: RelatedIssue, before: RelatedIssue | undefined, after: RelatedIssue | undefined) =>
  callSettled(
    api.PATCH("/repos/{owner}/{repo}/issues/{number}/sub_issues/priority", {
      params: { path: at },
      body: { sub_issue_id: child.id, ...(before ? { before_id: before.id } : {}), ...(after ? { after_id: after.id } : {}) },
    }),
  );

export function listLinks(at: At, kind: LinkKind) {
  if (kind === "blocked_by") return call(api.GET("/repos/{owner}/{repo}/issues/{number}/dependencies/blocked_by", { params: { path: at } })).then((r) => r.items);
  if (kind === "blocking") return call(api.GET("/repos/{owner}/{repo}/issues/{number}/dependencies/blocking", { params: { path: at } })).then((r) => r.items);
  return call(api.GET("/repos/{owner}/{repo}/issues/{number}/related", { params: { path: at } })).then((r) => r.items);
}

/** Links this issue to another. Blocking is recorded on the issue blocked. */
export async function addLink(at: At, kind: LinkKind, n: Named): Promise<void> {
  if (kind === "related") {
    await callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/related", { params: { path: at }, body: n }));
    return;
  }
  if (kind === "blocked_by") {
    await callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/dependencies/blocked_by", { params: { path: at }, body: n }));
    return;
  }
  const other = n.repository ? { ...splitName(n.repository), number: n.number } : { owner: at.owner, repo: at.repo, number: n.number };
  await callSettled(
    api.POST("/repos/{owner}/{repo}/issues/{number}/dependencies/blocked_by", { params: { path: other }, body: { repository: `${at.owner}/${at.repo}`, number: at.number } }),
  );
}

export async function removeLink(at: At, kind: LinkKind, other: RelatedIssue, self: Issue): Promise<void> {
  if (kind === "related") return done(api.DELETE("/repos/{owner}/{repo}/issues/{number}/related/{issue_id}", { params: { path: { ...at, issue_id: other.id } } }));
  if (kind === "blocked_by")
    return done(api.DELETE("/repos/{owner}/{repo}/issues/{number}/dependencies/blocked_by/{issue_id}", { params: { path: { ...at, issue_id: other.id } } }));
  return done(
    api.DELETE("/repos/{owner}/{repo}/issues/{number}/dependencies/blocked_by/{issue_id}", {
      params: { path: { ...splitName(other.repository), number: other.number, issue_id: self.id } },
    }),
  );
}
