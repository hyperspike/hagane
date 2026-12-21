// The SPA's API client: openapi-fetch over the generated types. There is no
// generated runtime code, only types, so the SPA ships one small dependency.
import createClient from "openapi-fetch";
import type { components, paths } from "./schema";

export type Repository = components["schemas"]["Repository"];
export type Problem = components["schemas"]["Problem"];
export type Approval = components["schemas"]["Approval"];

// The SPA talks to /api/ui with its session cookie. Cross-origin protection
// is enforced server-side from Sec-Fetch-Site, so no CSRF token is needed.
export const api = createClient<paths>({ baseUrl: "/api/ui", credentials: "same-origin" });

// Operations marked x-agent: approve declare a 202 Approval, so their data
// is typed "result or Approval". Only agents get a 202, and agents can't hold
// a session, so the SPA never sees one; settled() says so, checked at runtime.
export function settled<T>(r: { data?: T; response: Response }): Exclude<T, Approval> {
  if (r.response.status === 202) throw new Error("unexpected approval request on the UI surface");
  return r.data as Exclude<T, Approval>;
}

export async function archive(owner: string, repo: string): Promise<Repository> {
  const read = await api.GET("/repos/{owner}/{repo}", { params: { path: { owner, repo } } });
  if (read.error) throw read.error;
  const etag = read.response.headers.get("ETag") ?? "";
  const res = await api.PATCH("/repos/{owner}/{repo}", {
    params: { path: { owner, repo }, header: { "If-Match": etag } },
    body: { archived: true },
  });
  if (res.error) throw res.error satisfies Problem;
  return settled(res);
}

// Walks every page; cursor and limit are typed from the spec.
export async function allBranches(owner: string, repo: string): Promise<string[]> {
  const names: string[] = [];
  let cursor: string | undefined;
  do {
    const { data, error } = await api.GET("/repos/{owner}/{repo}/branches", {
      params: { path: { owner, repo }, query: { limit: 100, ...(cursor ? { cursor } : {}) } },
    });
    if (error) throw error;
    names.push(...data.items.map((b) => b.name));
    cursor = data.next_cursor ?? undefined;
  } while (cursor);
  return names;
}

// A compile-time check only, never called: the spec has no page-number
// pagination, so this must not compile.
export function _noPageNumbers() {
  // @ts-expect-error: no `page` query parameter.
  void api.GET("/repos/{owner}/{repo}/branches", { params: { path: { owner: "a", repo: "b" }, query: { page: 2 } } });
}

// The approvals inbox: what the human's agents are waiting on.
export async function pendingApprovals(): Promise<Approval[]> {
  const { data, error } = await api.GET("/user/approvals", { params: { query: { state: "pending" } } });
  if (error) throw error;
  return data.items;
}

export async function approve(id: string, reason?: string): Promise<Approval> {
  const { data, error } = await api.POST("/approvals/{approval_id}/approve", {
    params: { path: { approval_id: id } },
    body: reason ? { reason } : {},
  });
  if (error) throw error;
  return data;
}
