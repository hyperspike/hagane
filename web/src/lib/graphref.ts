// The graph pages' shared state: the branch whose graph they read, from
// ?ref= or the default branch, and the branches that have graphs.
import { computed, type Ref } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import { call, useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";

export function useGraphRef() {
  const route = useRoute();
  const { ref: repoRef, repo } = useRepo();
  const gitRef = computed(() => queryParam(route.query.ref) || repo.data!.default_branch);
  return { route, repoRef, repo, gitRef };
}

// A query parameter as one string, or "" when absent.
export const queryParam = (v: unknown): string => (typeof v === "string" ? v : Array.isArray(v) && typeof v[0] === "string" ? v[0] : "");

// A query parameter as a list: repeated, or one value.
export const queryList = (v: unknown): string[] => (Array.isArray(v) ? v.filter((x): x is string => typeof x === "string" && !!x) : typeof v === "string" && v ? [v] : []);

export function useGraphBranches(round?: Ref<number>) {
  const { ref: repoRef } = useRepo();
  return useLoad(
    () => [repoRef.value, round?.value ?? 0],
    () => call(api.GET("/repos/{owner}/{repo}/graph/branches", { params: { path: repoRef.value } })),
  );
}
