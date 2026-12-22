// An audit log is an org's or the enterprise's; the page is the same.
import { api } from "@/api/client";
import type { AuditEvent } from "@/api/types";
import { call } from "@/lib/load";

export interface AuditFilter {
  actor?: string;
  event?: string;
  resource?: string;
  run?: string;
  since?: string;
  until?: string;
  /** The enterprise's log only. */
  org?: string;
}
type Page = { items: AuditEvent[]; next_cursor?: string | null };

export interface AuditScope {
  name: string;
  list: (f: AuditFilter, cursor?: string) => Promise<Page>;
  /** The export, as a file. */
  export: (f: AuditFilter, format: "jsonl" | "csv") => Promise<Blob>;
}

async function blob<T extends { data?: unknown; error?: unknown; response: Response }>(p: Promise<T>): Promise<Blob> {
  const r = await p;
  if (!r.response.ok || !(r.data instanceof Blob)) throw new Error(`The export failed (${r.response.status}).`);
  return r.data;
}

/** An org's log takes no org filter. */
const noOrg = ({ org: _, ...f }: AuditFilter) => f;

export const orgAudit = (org: string): AuditScope => ({
  name: org,
  list: (f, c) => call(api.GET("/orgs/{org}/audit-log", { params: { path: { org }, query: { ...noOrg(f), limit: 50, ...(c ? { cursor: c } : {}) } } })),
  export: (f, format) => blob(api.GET("/orgs/{org}/audit-log/export", { params: { path: { org }, query: { ...noOrg(f), format } }, parseAs: "blob" })),
});

export const enterpriseAudit = (enterprise: string): AuditScope => ({
  name: enterprise,
  list: (f, c) => call(api.GET("/enterprises/{enterprise}/audit-log", { params: { path: { enterprise }, query: { ...f, limit: 50, ...(c ? { cursor: c } : {}) } } })),
  export: (f, format) => blob(api.GET("/enterprises/{enterprise}/audit-log/export", { params: { path: { enterprise }, query: { ...f, format } }, parseAs: "blob" })),
});

/** "repo:3f…" → ["repo", "3f…"]. */
export const resourceParts = (r: string): [string, string] => {
  const i = r.indexOf(":");
  return i < 0 ? [r, ""] : [r.slice(0, i), r.slice(i + 1)];
};
