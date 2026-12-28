// Writes from the SPA: a problem's detail for the person, and the repo's
// ETag for updateRepository's If-Match.
import { api, settled, type Approval } from "@/api/client";
import type { Problem, Repository, UpdateRepository } from "@/api/types";
import type { RepoRef } from "./links";
import { ApiError } from "./load";

/** A sentence for a failed write. */
export function failure(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.status === 412) return "The settings changed since this page loaded. Reload and try again.";
    if (e.status === 403 && e.problem?.code === "step_up_required") return "This needs a recent sign-in: sign in again (above), then try again.";
    if (e.status === 403) return e.problem?.detail ?? "You don't have permission to do that.";
    return e.problem?.errors?.map((f) => `${f.field}: ${f.message}`).join("; ") || e.message;
  }
  return "Something went wrong.";
}

/** PATCH the repo, read-then-write on its ETag. */
export async function updateRepo(r: RepoRef, body: UpdateRepository): Promise<Repository> {
  const read = await api.GET("/repos/{owner}/{repo}", { params: { path: r } });
  if (!read.data) throw new ApiError(read.response.status, read.error as Partial<Problem> | undefined);
  const etag = read.response.headers.get("ETag") ?? "";
  const res = await api.PATCH("/repos/{owner}/{repo}", { params: { path: r, header: { "If-Match": etag } }, body });
  if (res.error !== undefined || !res.data) throw new ApiError(res.response.status, res.error as Partial<Problem> | undefined);
  return settled(res);
}

/** call() for operations that may answer an agent's 202 Approval, which the SPA never gets. */
export async function callSettled<T>(p: Promise<{ data?: T; error?: unknown; response: Response }>): Promise<Exclude<T, Approval>> {
  const r = await p;
  if (r.error !== undefined || r.data === undefined) throw new ApiError(r.response.status, r.error as Partial<Problem> | undefined);
  return settled(r);
}

/** For writes that answer 204: throws the problem when there is one. */
export async function done(p: Promise<{ error?: unknown; response: Response }>): Promise<void> {
  const r = await p;
  if (!r.response.ok) throw new ApiError(r.response.status, r.error as Partial<Problem> | undefined);
}
