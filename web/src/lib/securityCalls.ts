// The security pages' calls (docs/design/security-signals.md §7.2), for
// an enterprise or an org: the same operations under two paths.
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import { call } from "@/lib/load";
import { done } from "@/lib/mutate";

export type SecurityScope = { kind: "enterprise"; slug: string } | { kind: "org"; login: string };
type Finding = components["schemas"]["SecurityFinding"];
type FindingPage = components["schemas"]["SecurityFindingPage"];
type CredentialList = components["schemas"]["MemberCredentialList"];
type SignalPage = components["schemas"]["SignalPage"];
type SightingList = components["schemas"]["SightingList"];
export type Decision = "dismiss" | "confirm" | "resolve";

export interface FindingQuery {
  state?: "open" | "dismissed" | "confirmed" | "resolved";
  rule?: string;
  actor?: string;
  cursor?: string;
}

const q = (f: FindingQuery) => ({
  limit: 30,
  ...(f.state ? { state: f.state } : {}),
  ...(f.rule ? { rule: f.rule } : {}),
  ...(f.actor ? { actor: f.actor } : {}),
  ...(f.cursor ? { cursor: f.cursor } : {}),
});

export function listFindings(s: SecurityScope, f: FindingQuery): Promise<FindingPage> {
  return s.kind === "enterprise"
    ? call(api.GET("/enterprises/{enterprise}/security/findings", { params: { path: { enterprise: s.slug }, query: q(f) } }))
    : call(api.GET("/orgs/{org}/security/findings", { params: { path: { org: s.login }, query: q(f) } }));
}

/** Opens a finding, with its evidence: audited in works-council mode. */
export function getFinding(s: SecurityScope, id: string): Promise<Finding> {
  return s.kind === "enterprise"
    ? call(api.GET("/enterprises/{enterprise}/security/findings/{finding_id}", { params: { path: { enterprise: s.slug, finding_id: id } } }))
    : call(api.GET("/orgs/{org}/security/findings/{finding_id}", { params: { path: { org: s.login, finding_id: id } } }));
}

export function decide(s: SecurityScope, id: string, d: Decision, note: string): Promise<Finding> {
  const body = note ? { note } : {};
  if (s.kind === "enterprise") {
    const path = { enterprise: s.slug, finding_id: id };
    if (d === "dismiss") return call(api.POST("/enterprises/{enterprise}/security/findings/{finding_id}/dismiss", { params: { path }, body }));
    if (d === "confirm") return call(api.POST("/enterprises/{enterprise}/security/findings/{finding_id}/confirm", { params: { path }, body }));
    return call(api.POST("/enterprises/{enterprise}/security/findings/{finding_id}/resolve", { params: { path }, body }));
  }
  const path = { org: s.login, finding_id: id };
  if (d === "dismiss") return call(api.POST("/orgs/{org}/security/findings/{finding_id}/dismiss", { params: { path }, body }));
  if (d === "confirm") return call(api.POST("/orgs/{org}/security/findings/{finding_id}/confirm", { params: { path }, body }));
  return call(api.POST("/orgs/{org}/security/findings/{finding_id}/resolve", { params: { path }, body }));
}

export function memberCredentials(s: SecurityScope, login: string): Promise<CredentialList> {
  return s.kind === "enterprise"
    ? call(api.GET("/enterprises/{enterprise}/members/{login}/credentials", { params: { path: { enterprise: s.slug, login } } }))
    : call(api.GET("/orgs/{org}/members/{login}/credentials", { params: { path: { org: s.login, login } } }));
}

/** Freezes or thaws a member (credential empty) or one credential. */
export async function setFrozen(s: SecurityScope, login: string, credential: string, freeze: boolean, reason: string): Promise<boolean> {
  const fbody = reason ? { reason } : {};
  const ubody = {};
  if (s.kind === "enterprise") {
    const base = { enterprise: s.slug, login };
    if (credential) {
      const path = { ...base, credential_id: credential };
      return freeze
        ? (await call(api.POST("/enterprises/{enterprise}/members/{login}/credentials/{credential_id}/freeze", { params: { path }, body: fbody }))).changed
        : (await call(api.POST("/enterprises/{enterprise}/members/{login}/credentials/{credential_id}/unfreeze", { params: { path }, body: ubody }))).changed;
    }
    return freeze
      ? (await call(api.POST("/enterprises/{enterprise}/members/{login}/freeze", { params: { path: base }, body: fbody }))).changed
      : (await call(api.POST("/enterprises/{enterprise}/members/{login}/unfreeze", { params: { path: base }, body: ubody }))).changed;
  }
  const base = { org: s.login, login };
  if (credential) {
    const path = { ...base, credential_id: credential };
    return freeze
      ? (await call(api.POST("/orgs/{org}/members/{login}/credentials/{credential_id}/freeze", { params: { path }, body: fbody }))).changed
      : (await call(api.POST("/orgs/{org}/members/{login}/credentials/{credential_id}/unfreeze", { params: { path }, body: ubody }))).changed;
  }
  return freeze
    ? (await call(api.POST("/orgs/{org}/members/{login}/freeze", { params: { path: base }, body: fbody }))).changed
    : (await call(api.POST("/orgs/{org}/members/{login}/unfreeze", { params: { path: base }, body: ubody }))).changed;
}

export function revokeCredential(s: SecurityScope, login: string, credential: string): Promise<void> {
  return s.kind === "enterprise"
    ? done(api.DELETE("/enterprises/{enterprise}/members/{login}/credentials/{credential_id}", { params: { path: { enterprise: s.slug, login, credential_id: credential } } }))
    : done(api.DELETE("/orgs/{org}/members/{login}/credentials/{credential_id}", { params: { path: { org: s.login, login, credential_id: credential } } }));
}

/** A member's signals, as the scope may see them: an org's, the org's only. */
export function memberSignals(s: SecurityScope, actor: string, cursor?: string): Promise<SignalPage> {
  const query = { actor, limit: 50, ...(cursor ? { cursor } : {}) };
  return s.kind === "enterprise"
    ? call(api.GET("/enterprises/{enterprise}/signals", { params: { path: { enterprise: s.slug }, query } }))
    : call(api.GET("/orgs/{org}/signals", { params: { path: { org: s.login }, query } }));
}

/** A member's sightings: the enterprise's owners only see sign-ins. */
export function memberSightings(s: SecurityScope, actor: string): Promise<SightingList> | null {
  return s.kind === "enterprise"
    ? call(api.GET("/enterprises/{enterprise}/sightings", { params: { path: { enterprise: s.slug }, query: { actor, limit: 100 } } }))
    : null;
}

export const scopeKey = (s: SecurityScope) => (s.kind === "enterprise" ? `e:${s.slug}` : `o:${s.login}`);
