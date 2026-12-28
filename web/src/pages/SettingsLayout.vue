<script setup lang="ts">
// A repo's settings: a menu of the sections the viewer may see, and the
// section. General holds the repo itself, its collaborators and the danger
// zone; Webhooks its hooks and their deliveries.
import { computed, watchEffect } from "vue";
import { useRoute, useRouter } from "vue-router";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import { hooksLink, rulesLink, settingsLink } from "@/lib/links";
import { ApiError } from "@/lib/load";
import { useRepo } from "@/lib/repo";
import { SETTINGS_PERMS } from "@/lib/settings";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const can = (p: string) => !!repo.data?.viewer_permissions?.includes(p);
const any = computed(() => SETTINGS_PERMS.some(can));
const general = computed(() => SETTINGS_PERMS.filter((p) => p !== "repo.webhooks.read" && p !== "repo.deploykeys.read" && p !== "repo.secretalerts.read" && p !== "repo.environments.write" && p !== "repo.agenthidden.read" && p !== "repo.issues.triage").some(can));
const section = computed(() => {
  const n = String(route.name);
  return n.startsWith("settings-hook") ? "hooks" : n.startsWith("settings-rule") ? "rules" : n === "settings-approval-rules" ? "approval-rules" : n === "settings-runners" ? "runners" : n === "settings-secrets" ? "secrets" : n.startsWith("settings-environment") ? "environments" : n === "settings-deploy-keys" ? "deploy-keys" : n === "settings-secret-scanning" ? "secret-scanning" : n === "settings-agent-tasks" ? "agent-tasks" : n === "settings-agent-hidden" ? "agent-hidden" : n === "settings-reported" ? "reported" : "general";
});
const allowed = computed(() =>
  section.value === "hooks" ? can("repo.webhooks.read") : section.value === "rules" || section.value === "approval-rules" ? can("repo.rulesets.read") : section.value === "runners" ? can("repo.runners.write") : section.value === "secrets" ? can("repo.secrets.write") : section.value === "environments" ? can("repo.environments.write") || can("repo.secrets.write") : section.value === "deploy-keys" ? can("repo.deploykeys.read") : section.value === "secret-scanning" ? can("repo.secretalerts.read") : section.value === "agent-tasks" ? can("repo.settings.write") : section.value === "agent-hidden" ? can("repo.agenthidden.read") : section.value === "reported" ? can("repo.issues.triage") : general.value,
);
// Those who only triage have only Reported content: the bare URL opens it.
const router = useRouter();
watchEffect(() => {
  if (repo.data && section.value === "general" && !general.value && can("repo.issues.triage")) void router.replace({ name: "settings-reported", params: { owner: repoRef.value.owner, repo: repoRef.value.repo } });
});
const denied = new ApiError(403, { title: "Forbidden", detail: "You can't change this repository's settings." });
</script>

<template>
  <div class="container page">
    <ErrorState v-if="!any" :error="denied" />
    <div v-else class="settings-layout">
      <nav class="settings-nav" aria-label="Settings">
        <RouterLink v-if="general" :to="settingsLink(repoRef)" :class="{ on: section === 'general' }" :aria-current="section === 'general' ? 'page' : undefined">
          <Icon name="gear" />General
        </RouterLink>
        <RouterLink v-if="can('repo.rulesets.read')" :to="rulesLink(repoRef)" :class="{ on: section === 'rules' }" :aria-current="section === 'rules' ? 'page' : undefined">
          <Icon name="shield-lock" />Rulesets
        </RouterLink>
        <RouterLink v-if="can('repo.rulesets.read')" :to="{ name: 'settings-approval-rules', params: { owner: repoRef.owner, repo: repoRef.repo } }" :class="{ on: section === 'approval-rules' }" :aria-current="section === 'approval-rules' ? 'page' : undefined">
          <Icon name="people" />Approval rules
        </RouterLink>
        <RouterLink v-if="can('repo.runners.write')" :to="{ name: 'settings-runners', params: { owner: repoRef.owner, repo: repoRef.repo } }" :class="{ on: section === 'runners' }" :aria-current="section === 'runners' ? 'page' : undefined">
          <Icon name="cpu" />Runners
        </RouterLink>
        <RouterLink v-if="can('repo.secrets.write')" :to="{ name: 'settings-secrets', params: { owner: repoRef.owner, repo: repoRef.repo } }" :class="{ on: section === 'secrets' }" :aria-current="section === 'secrets' ? 'page' : undefined">
          <Icon name="lock" />Secrets and variables
        </RouterLink>
        <RouterLink v-if="can('repo.environments.write') || can('repo.secrets.write')" :to="{ name: 'settings-environments', params: { owner: repoRef.owner, repo: repoRef.repo } }" :class="{ on: section === 'environments' }" :aria-current="section === 'environments' ? 'page' : undefined">
          <Icon name="rocket" />Environments
        </RouterLink>
        <RouterLink v-if="can('repo.deploykeys.read')" :to="{ name: 'settings-deploy-keys', params: { owner: repoRef.owner, repo: repoRef.repo } }" :class="{ on: section === 'deploy-keys' }" :aria-current="section === 'deploy-keys' ? 'page' : undefined">
          <Icon name="key" />Deploy keys
        </RouterLink>
        <RouterLink v-if="can('repo.secretalerts.read')" :to="{ name: 'settings-secret-scanning', params: { owner: repoRef.owner, repo: repoRef.repo } }" :class="{ on: section === 'secret-scanning' }" :aria-current="section === 'secret-scanning' ? 'page' : undefined">
          <Icon name="shield" />Secret scanning
        </RouterLink>
        <RouterLink v-if="can('repo.settings.write')" :to="{ name: 'settings-agent-tasks', params: { owner: repoRef.owner, repo: repoRef.repo } }" :class="{ on: section === 'agent-tasks' }" :aria-current="section === 'agent-tasks' ? 'page' : undefined">
          <Icon name="cpu" />Agent tasks
        </RouterLink>
        <RouterLink v-if="can('repo.agenthidden.read')" :to="{ name: 'settings-agent-hidden', params: { owner: repoRef.owner, repo: repoRef.repo } }" :class="{ on: section === 'agent-hidden' }" :aria-current="section === 'agent-hidden' ? 'page' : undefined">
          <Icon name="eye-closed" />Hidden from agents
        </RouterLink>
        <RouterLink v-if="can('repo.issues.triage')" :to="{ name: 'settings-reported', params: { owner: repoRef.owner, repo: repoRef.repo } }" :class="{ on: section === 'reported' }" :aria-current="section === 'reported' ? 'page' : undefined">
          <Icon name="alert" />Reported content
        </RouterLink>
        <RouterLink v-if="can('repo.webhooks.read')" :to="hooksLink(repoRef)" :class="{ on: section === 'hooks' }" :aria-current="section === 'hooks' ? 'page' : undefined">
          <Icon name="webhook" />Webhooks
        </RouterLink>
      </nav>
      <div class="settings-main">
        <RouterView v-if="allowed" />
        <ErrorState v-else :error="denied" />
      </div>
    </div>
  </div>
</template>

