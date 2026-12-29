// The enterprise whose settings are open. Your permissions come with your
// session; you only ever administer your own enterprise.
import { computed, inject, provide, type ComputedRef, type InjectionKey } from "vue";
import type { IconName } from "@/icons.gen";
import { session } from "@/lib/session";

export interface EnterpriseContext {
  slug: ComputedRef<string>;
  can: (permission: string) => boolean;
}
const KEY: InjectionKey<EnterpriseContext> = Symbol("enterprise");
export const provideEnterprise = (c: EnterpriseContext) => provide(KEY, c);
export function useEnterprise(): EnterpriseContext {
  const c = inject(KEY);
  if (!c) throw new Error("useEnterprise outside the enterprise settings");
  return c;
}

export interface Section {
  key: string;
  label: string;
  icon: IconName;
  /** Any of these shows it. */
  perms: string[];
}
/** The sections, in menu order. */
export const SECTIONS: Section[] = [
  { key: "orgs", label: "Organizations", icon: "organization", perms: ["enterprise.orgs.create", "enterprise.orgs.restore"] },
  { key: "bots", label: "Bots", icon: "hubot", perms: ["enterprise.bots.read"] },
  { key: "roles", label: "Roles", icon: "people", perms: ["enterprise.roles.read"] },
  { key: "properties", label: "Custom properties", icon: "tag", perms: ["enterprise.properties.read"] },
  { key: "rules", label: "Rulesets", icon: "shield-lock", perms: ["enterprise.rulesets.read"] },
  { key: "licence-policy", label: "Licence policy", icon: "law", perms: ["enterprise.rulesets.read"] },
  { key: "idps", label: "Sign-in", icon: "key", perms: ["enterprise.idps.read"] },
  { key: "passkeys", label: "Passkeys", icon: "passkey-fill", perms: ["enterprise.passkeys.read"] },
  { key: "local-accounts", label: "Local accounts", icon: "person", perms: ["enterprise.idps.read"] },
  { key: "ip-allowlist", label: "IP allowlist", icon: "globe", perms: ["enterprise.ipallowlist.read"] },
  { key: "ssh-cas", label: "SSH certificates", icon: "shield-lock", perms: ["enterprise.security.read"] },
  { key: "imports", label: "Imports", icon: "download", perms: ["enterprise.imports.read"] },
  { key: "workloads", label: "Workload identity", icon: "cpu", perms: ["enterprise.spiffe.read", "enterprise.agentissuers.read"] },
  { key: "holds", label: "Retention and holds", icon: "lock", perms: ["enterprise.retention.read", "enterprise.holds.read"] },
  { key: "overrides", label: "Emergency overrides", icon: "shield", perms: ["enterprise.overrides.read"] },
  { key: "impersonation", label: "Impersonation", icon: "eye", perms: ["enterprise.impersonation.read"] },
  { key: "abuse", label: "Abuse reports", icon: "alert", perms: ["enterprise.abuse.read"] },
  { key: "security", label: "Security", icon: "shield", perms: ["enterprise.security.read", "enterprise.vulnerabilities.read"] },
  { key: "audit", label: "Audit log", icon: "log", perms: ["enterprise.audit.read"] },
  { key: "audit-storage", label: "Audit storage", icon: "archive", perms: ["enterprise.audit.read"] },
  { key: "licence", label: "Licence", icon: "key", perms: ["enterprise.licence.read"] },
  { key: "storage", label: "Storage", icon: "stack", perms: ["enterprise.storage.read"] },
  { key: "health", label: "Health", icon: "pulse", perms: ["enterprise.health.read"] },
];

/** Whether you may open your enterprise's settings at all, and where. */
export const myEnterprise = computed(() => {
  const u = session.user;
  if (!u?.enterprise || u.kind !== "user") return null;
  const has = (p: string) => u.enterprise_permissions.includes(p);
  return SECTIONS.some((s) => s.perms.some(has)) ? u.enterprise : null;
});
