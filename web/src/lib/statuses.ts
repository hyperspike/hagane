// Commit statuses, as checks report them. One request per commit, shared
// by everything on the page that shows it, and kept for a short while.
import { reactive, watch } from "vue";
import { api } from "@/api/client";
import type { CombinedStatus } from "@/api/types";
import { call } from "@/lib/load";
import type { RepoRef } from "@/lib/links";

const TTL = 30_000;
const cache = new Map<string, { at: number; p: Promise<CombinedStatus | null> }>();

/** The combined status of a commit; null when it can't be read. */
export function combinedStatus(repo: RepoRef, sha: string, fresh = false): Promise<CombinedStatus | null> {
  const key = `${repo.owner}/${repo.repo}@${sha}`;
  const hit = cache.get(key);
  if (hit && !fresh && Date.now() - hit.at < TTL) return hit.p;
  const p = call(api.GET("/repos/{owner}/{repo}/commits/{sha}/status", { params: { path: { ...repo, sha } } })).catch(() => null);
  cache.set(key, { at: Date.now(), p });
  return p;
}

/** A commit's combined status, following the commit as it changes. */
export function useStatus(src: () => { repo: RepoRef; sha: string | undefined } | undefined) {
  const s = reactive({ data: null as CombinedStatus | null });
  let seq = 0;
  const load = async (fresh = false) => {
    const v = src();
    const n = ++seq;
    if (!v?.sha) return void (s.data = null);
    const got = await combinedStatus(v.repo, v.sha, fresh);
    if (n === seq) s.data = got;
  };
  watch(() => { const v = src(); return v ? `${v.repo.owner}/${v.repo.repo}@${v.sha}` : ""; }, () => load(), { immediate: true });
  return Object.assign(s, { reload: () => load(true) });
}

export { safeTarget, stateClass, stateIcon, stateWords, summary } from "./checks";
