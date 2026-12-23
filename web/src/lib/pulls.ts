import type { Pull } from "@/api/types";
import type { RepoRef } from "@/lib/links";

/** The head as people write it: "owner:branch" when it is in a fork. */
export function headLabel(p: Pull): string {
  const repo = p.head.repo || p.head.imported_repo;
  return p.head.cross_repo && repo ? `${repo.split("/")[0]}:${p.head.ref}` : p.head.ref;
}

/** The repo the head branch is in, or undefined once a fork is gone. */
export function headRepo(p: Pull, base: RepoRef): RepoRef | undefined {
  if (!p.head.cross_repo) return base;
  const [owner, repo] = (p.head.repo ?? "").split("/");
  return owner && repo ? { owner, repo } : undefined;
}
