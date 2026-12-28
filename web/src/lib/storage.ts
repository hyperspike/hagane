// Org storage (docs/design/org-quotas-and-health.md): the words for its
// kinds and where a limit comes from.
import type { components } from "@/api/schema";

type Category = components["schemas"]["StorageCategory"]["category"];
type From = components["schemas"]["OrgStorage"]["quota_from"];

export const CATEGORY_LABEL: Record<Category, string> = {
  git: "Git data",
  lfs: "Git LFS files",
  packages: "Packages",
  artifacts: "Actions artifacts",
  caches: "Actions caches",
  attachments: "Issue and pull request attachments",
  releases: "Release files",
  chat: "Channel attachments",
};

export const LIMIT_FROM: Record<From, string> = {
  org: "the organization's own limit",
  enterprise: "the enterprise's default",
  instance: "the server's default",
};

/** The percentage of quota used, 0 with no limit. */
export function storageShare(used: number, quota: number): number {
  return quota > 0 ? Math.round((used / quota) * 100) : 0;
}

const UNITS: Record<string, number> = { "": 1, B: 1, K: 1024, KB: 1024, KIB: 1024, M: 1024 ** 2, MB: 1024 ** 2, MIB: 1024 ** 2, G: 1024 ** 3, GB: 1024 ** 3, GIB: 1024 ** 3, T: 1024 ** 4, TB: 1024 ** 4, TIB: 1024 ** 4 };

/** Bytes from "50 GiB", "2T" or "1048576"; null when it isn't a size. "" and "0" are 0. */
export function parseSize(s: string): number | null {
  const m = /^\s*(\d+(?:\.\d+)?)\s*([a-zA-Z]*)\s*$/.exec(s);
  if (!s.trim()) return 0;
  if (!m) return null;
  const unit = UNITS[m[2]!.toUpperCase()];
  if (unit === undefined) return null;
  return Math.round(Number(m[1]) * unit);
}
