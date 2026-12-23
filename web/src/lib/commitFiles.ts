// Making a commit from the browser, and what it needs to know first.
import { api } from "@/api/client";
import type { CommitChange } from "./edit";
import type { RepoRef } from "./links";
import { ApiError, call } from "./load";
import { callSettled } from "./mutate";

/** The commit branch is at; "" in a repo with no branches yet. A tag or anything else isn't one: files change on branches. */
export async function branchHead(r: RepoRef, branch: string): Promise<string> {
  let cursor: string | undefined;
  let any = false;
  do {
    const p = await call(api.GET("/repos/{owner}/{repo}/branches", { params: { path: r, query: { limit: 100, ...(cursor ? { cursor } : {}) } } }));
    const b = p.items.find((b) => b.name === branch);
    if (b) return b.commit;
    any ||= p.items.length > 0;
    cursor = p.next_cursor ?? undefined;
  } while (cursor);
  if (any) throw new ApiError(404, { title: "Not a branch", detail: `${branch} isn't a branch, so nothing can be committed to it. Pick a branch first.` });
  return "";
}

export interface CommitTo {
  /** The branch the files were read from. */
  base: string;
  /** Its head then; empty for a repo with no commits. */
  head: string;
  /** A new branch to commit to instead, or "". */
  newBranch: string;
  message: string;
}

export const commitFiles = (r: RepoRef, to: CommitTo, changes: CommitChange[]) =>
  callSettled(
    api.POST("/repos/{owner}/{repo}/commits", {
      params: { path: r },
      body: {
        branch: to.newBranch || to.base,
        ...(to.newBranch ? { from: to.base } : {}),
        ...(to.head ? { expected_head: to.head } : {}),
        message: to.message,
        changes,
      },
    }),
  );

/** Whether path is at ref. */
export async function exists(r: RepoRef, ref: string, path: string): Promise<boolean> {
  try {
    await call(api.GET("/repos/{owner}/{repo}/blob", { params: { path: r, query: { ref, path } } }));
    return true;
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return false;
    throw e;
  }
}

/** A file's bytes as base64. */
export async function base64(f: Blob): Promise<string> {
  const url = await new Promise<string>((ok, no) => {
    const r = new FileReader();
    r.onload = () => ok(r.result as string);
    r.onerror = () => no(r.error ?? new Error("unreadable"));
    r.readAsDataURL(f);
  });
  return url.slice(url.indexOf(",") + 1);
}
