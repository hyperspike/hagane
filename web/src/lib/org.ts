// The org whose settings are open, loaded once by the layout and shared
// with its sections.
import { inject, provide, type ComputedRef, type InjectionKey } from "vue";
import type { Organization } from "@/api/types";
import type { Loaded } from "@/lib/load";

export interface OrgContext {
  login: ComputedRef<string>;
  org: Loaded<Organization>;
  can: (permission: string) => boolean;
}
const KEY: InjectionKey<OrgContext> = Symbol("org");
export const provideOrg = (c: OrgContext) => provide(KEY, c);
export function useOrg(): OrgContext {
  const c = inject(KEY);
  if (!c) throw new Error("useOrg outside the org settings");
  return c;
}

/** Any of these opens an org's settings; each section asks for its own. */
export const ORG_SETTINGS_PERMS = ["org.delete", "org.profile.write", "org.email.write", "org.channels.admin", "org.members.read", "org.teams.read", "org.bots.read", "org.agents.read", "org.rulesets.read", "org.runners.write", "org.secrets.write", "org.webhooks.read", "org.audit.read", "org.transfers.respond", "org.imports.read", "org.graph.settings.read", "org.ipallowlist.read", "org.issues.types.write", "org.issues.fields.write", "org.labels.write", "org.iterations.write", "org.autolinks.write", "org.integrations.write", "org.agentbudgets.read", "org.agentmodels.read", "org.agenthidden.read", "org.security.read", "org.vulnerabilities.read", "org.storage.read"];
