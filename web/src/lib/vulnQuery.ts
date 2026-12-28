// The security overview's filters (docs/design/security-overview.md), as
// the vulnerability reads take them.
import type { components } from "@/api/schema";

export type VulnKind = components["schemas"]["VulnerabilityKind"];
export type VulnSeverity = components["schemas"]["VulnerabilitySeverity"];
export type VulnState = components["schemas"]["VulnerabilityStateFilter"];

export interface VulnQuery {
  kind?: VulnKind | "";
  severity?: VulnSeverity | "";
  state?: VulnState;
  reachable?: "true" | "false" | "";
  repo?: string;
  minAge?: number;
  maxAge?: number;
}

/** The query's filters as the API takes them: empty ones left out. */
export function vulnParams(f: VulnQuery) {
  return {
    ...(f.kind ? { kind: f.kind } : {}),
    ...(f.severity ? { severity: f.severity } : {}),
    ...(f.state ? { state: f.state } : {}),
    ...(f.reachable ? { reachable: f.reachable } : {}),
    ...(f.repo ? { repo: f.repo } : {}),
    ...(f.minAge ? { min_age_days: f.minAge } : {}),
    ...(f.maxAge ? { max_age_days: f.maxAge } : {}),
  };
}
