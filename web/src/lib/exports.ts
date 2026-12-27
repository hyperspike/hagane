// Org exports (docs/design/org-export.md): how one stands, in words.
import type { OrgExport } from "@/api/types";
import { plural } from "./format.ts";

/** A word for where an export is. */
export function exportState(x: Pick<OrgExport, "state" | "error">): string {
  switch (x.state) {
    case "queued":
      return "Waiting to start";
    case "running":
      return x.error ? "Being written, after a failure" : "Being written";
    case "finished":
      return "Ready to download";
    case "failed":
      return "Failed";
    case "deleted":
      return "Deleted";
  }
  return x.state;
}

/** How far a running export has got. */
export function exportProgress(x: Pick<OrgExport, "units" | "units_done" | "counts">): string {
  if (!x.units) return "starting";
  const repos = x.counts.repos ?? 0;
  return `${x.units_done} of ${x.units} parts of the organization, ${plural(repos, "repository", "repositories")} so far`;
}

/** Where a part downloads from. */
export function partURL(org: string, id: string, n: number): string {
  return `/api/v1/orgs/${encodeURIComponent(org)}/exports/${encodeURIComponent(id)}/parts/${n}`;
}
