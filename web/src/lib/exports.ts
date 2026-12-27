// Org exports (docs/design/org-export.md): how one stands, in words.
import type { OrgExport, OrgExportImport } from "@/api/types";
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

/** Where a legal hold's export's part downloads from. */
export function holdPartURL(enterprise: string, hold: string, id: string, n: number): string {
  const e = encodeURIComponent;
  return `/api/v1/enterprises/${e(enterprise)}/legal-holds/${e(hold)}/exports/${e(id)}/parts/${n}`;
}

/** A word for where an import of an export is. */
export function importState(x: Pick<OrgExportImport, "state" | "error" | "parts" | "parts_here">): string {
  switch (x.state) {
    case "uploading":
      return `Waiting for its parts: ${x.parts_here} of ${x.parts} here`;
    case "queued":
      return "Waiting to start";
    case "running":
      return x.error ? "Being brought in, after a failure" : "Being brought in";
    case "finished":
      return "Brought in";
    case "failed":
      return "Failed";
  }
  return x.state;
}

/** How far a running import has got. */
export function importProgress(x: Pick<OrgExportImport, "units" | "units_done" | "counts" | "parts" | "parts_here">): string {
  if (x.parts_here < x.parts) return `fetching its parts: ${x.parts_here} of ${x.parts} here`;
  if (!x.units) return "checking the parts";
  const repos = x.counts.repos ?? 0;
  return `${x.units_done} of ${x.units} steps, ${plural(repos, "repository", "repositories")} so far`;
}

/** Where an import's parts came from, in words. */
export function importFrom(x: Pick<OrgExportImport, "from_export" | "source" | "parts">): string {
  if (x.from_export) return "from an export here";
  if (x.source?.kind === "hagane") {
    let host = x.source.url;
    try {
      host = new URL(x.source.url).host;
    } catch {
      // As given.
    }
    return `from ${x.source.org ?? "an org"} on ${host}`;
  }
  if (x.source?.kind === "bucket") return `from ${x.source.url}`;
  return x.parts === 1 ? "1 uploaded part" : `${x.parts} uploaded parts`;
}

const HOW: [string, string, string][] = [
  ["same", "account matched by login", "accounts matched by login"],
  ["identity", "matched by sign-in", "matched by sign-in"],
  ["unmapped", "kept as a name from the export", "kept as names from the export"],
  ["ghost", "deleted account", "deleted accounts"],
];

/** Who the export's people became, in words: the most common first. */
export function importPeople(people: Record<string, number>): string {
  const parts = HOW.filter(([k]) => people[k]).map(([k, one, many]) => `${people[k]} ${people[k] === 1 ? one : many}`);
  return parts.length ? parts.join(", ") : "nobody yet";
}

/** Upload order: a part's number is the last number in its file's name
 * (<org>-export-<id>-0002.tar), else the order chosen. */
export function partOrder<T extends { name: string }>(files: T[]): T[] {
  const n = (f: T) => Number(/(\d+)\.tar$/i.exec(f.name)?.[1] ?? NaN);
  return files.every((f) => !Number.isNaN(n(f))) ? [...files].sort((a, b) => n(a) - n(b)) : [...files];
}
