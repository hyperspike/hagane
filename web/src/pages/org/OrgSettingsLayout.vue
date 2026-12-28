<script setup lang="ts">
// An org's settings: its name and picture above, a menu of the sections
// the viewer may see, and the section.
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { orgSettingsLink, ownerLink, param } from "@/lib/links";
import { ApiError, call, useLoad } from "@/lib/load";
import { ORG_SETTINGS_PERMS, provideOrg } from "@/lib/org";

const route = useRoute();
const login = computed(() => param(route.params.org));
const org = useLoad(login, () => call(api.GET("/orgs/{org}", { params: { path: { org: login.value } } })));
const can = (p: string) => !!org.data?.viewer_permissions.includes(p);
provideOrg({ login, org, can });

const sections = computed(() =>
  [
    { key: "", label: "General", icon: "gear", show: can("org.delete") || can("org.profile.write") || can("org.email.write") || can("org.channels.admin") },
    { key: "members", label: "Members", icon: "person", show: can("org.members.read") },
    { key: "teams", label: "Teams", icon: "people", show: can("org.teams.read") },
    { key: "transfers", label: "Transfers", icon: "repo", show: can("org.transfers.respond") },
    { key: "imports", label: "Imports", icon: "download", show: can("org.imports.read") },
    { key: "export", label: "Export", icon: "archive", show: can("org.export") },
    // Restoring needs repo.restore on each repo, which org admins hold.
    { key: "deleted", label: "Deleted repositories", icon: "trash", show: can("org.delete") },
    { key: "labels", label: "Labels", icon: "tag", show: can("org.labels.write") },
    { key: "iterations", label: "Iterations", icon: "clock", show: can("org.iterations.write") },
    { key: "autolinks", label: "Autolinks", icon: "link", show: can("org.autolinks.write") },
    { key: "slack", label: "Slack", icon: "comment-discussion", show: can("org.integrations.write") },
    { key: "jira", label: "Jira", icon: "link", show: can("org.integrations.write") },
    { key: "issue-types", label: "Issue types and fields", icon: "issue-opened", show: can("org.issues.types.write") || can("org.issues.fields.write") },
    { key: "bots", label: "Bots", icon: "hubot", show: can("org.bots.read") },
    { key: "agents", label: "Agents", icon: "cpu", show: can("org.agents.read") },
    { key: "outside-agents", label: "Outside agents", icon: "link", show: can("org.agents.read") },
    { key: "agent-budgets", label: "Agent budgets", icon: "pulse", show: can("org.agentbudgets.read") },
    { key: "agent-models", label: "Agent models", icon: "cpu", show: can("org.agentmodels.read") },
    { key: "agent-hidden", label: "Hidden from agents", icon: "eye-closed", show: can("org.agenthidden.read") },
    { key: "rules", label: "Rulesets", icon: "shield-lock", show: can("org.rulesets.read") },
    { key: "approval-rules", label: "Approval rules", icon: "people", show: can("org.rulesets.read") },
    { key: "actions-policy", label: "Actions policy", icon: "workflow", show: can("org.rulesets.read") },
    { key: "licence-policy", label: "Licence policy", icon: "law", show: can("org.rulesets.read") },
    { key: "code-graph", label: "Code graph", icon: "graph", show: can("org.graph.settings.read") },
    { key: "packages", label: "Packages", icon: "package", show: can("org.packages.read") },
    { key: "storage", label: "Storage", icon: "stack", show: can("org.storage.read") },
    { key: "runners", label: "Runners", icon: "cpu", show: can("org.runners.write") },
    { key: "secrets", label: "Secrets and variables", icon: "lock", show: can("org.secrets.write") },
    { key: "ip-allowlist", label: "IP allowlist", icon: "globe", show: can("org.ipallowlist.read") },
    { key: "hooks", label: "Webhooks", icon: "webhook", show: can("org.webhooks.read") },
    { key: "security", label: "Security", icon: "shield", show: can("org.security.read") || can("org.vulnerabilities.read") || can("org.members.read") },
    { key: "blocks", label: "Blocked people", icon: "blocked", show: can("org.members.write") },
    { key: "audit", label: "Audit log", icon: "log", show: can("org.audit.read") },
  ].filter((s) => s.show) as {
    key: "" | "members" | "transfers" | "imports" | "export" | "deleted" | "labels" | "issue-types" | "teams" | "bots" | "agents" | "outside-agents" | "agent-budgets" | "agent-models" | "agent-hidden" | "rules" | "approval-rules" | "actions-policy" | "licence-policy" | "code-graph" | "packages" | "storage" | "runners" | "secrets" | "ip-allowlist" | "hooks" | "security" | "blocks" | "audit";
    label: string;
    icon: "gear" | "person" | "people" | "repo" | "download" | "trash" | "tag" | "issue-opened" | "hubot" | "cpu" | "link" | "pulse" | "eye-closed" | "shield-lock" | "workflow" | "graph" | "package" | "stack" | "lock" | "globe" | "webhook" | "shield" | "blocked" | "log" | "law";
  }[],
);
const section = computed(() => {
  const n = String(route.name);
  return n === "org-team" ? "teams" : n === "org-bot" ? "bots" : n === "org-agent" ? "agents" : n.startsWith("org-import") ? "imports" : n.startsWith("org-rule") ? "rules" : n.startsWith("org-hook") ? "hooks" : n === "org-settings" ? "" : n.replace("org-", "");
});
const allowed = computed(() => sections.value.some((s) => s.key === section.value));
const denied = new ApiError(403, { title: "Forbidden", detail: "You can't change this organization's settings." });
const any = computed(() => ORG_SETTINGS_PERMS.some(can));
</script>

<template>
  <div class="container page stack">
    <ErrorState v-if="org.error" :error="org.error" />
    <Loading v-else-if="!org.data" />
    <template v-else>
      <header class="org-head">
        <Avatar :name="org.data.login" :src="org.data.avatar_url" :size="32" square />
        <h1 class="h1">
          <RouterLink :to="ownerLink(org.data.login)" class="link-plain">{{ org.data.name || org.data.login }}</RouterLink>
          <span class="muted"> · Settings</span>
        </h1>
      </header>
      <ErrorState v-if="!any" :error="denied" />
      <div v-else class="settings-layout">
        <nav class="settings-nav" aria-label="Organization settings">
          <RouterLink
            v-for="s in sections"
            :key="s.key"
            :to="orgSettingsLink(org.data.login, s.key)"
            :class="{ on: section === s.key }"
            :aria-current="section === s.key ? 'page' : undefined"
          >
            <Icon :name="s.icon" />{{ s.label }}
          </RouterLink>
        </nav>
        <div class="settings-main">
          <RouterView v-if="allowed" />
          <ErrorState v-else :error="denied" />
        </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
.org-head {
  display: flex;
  align-items: center;
  gap: var(--space-3);
}

.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: normal;
}

</style>
