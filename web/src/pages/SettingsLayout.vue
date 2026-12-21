<script setup lang="ts">
// A repo's settings: a menu of the sections the viewer may see, and the
// section. General holds the repo itself, its collaborators and the danger
// zone; Webhooks its hooks and their deliveries.
import { computed } from "vue";
import { useRoute } from "vue-router";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import { hooksLink, settingsLink } from "@/lib/links";
import { ApiError } from "@/lib/load";
import { useRepo } from "@/lib/repo";
import { SETTINGS_PERMS } from "@/lib/settings";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const can = (p: string) => !!repo.data?.viewer_permissions?.includes(p);
const any = computed(() => SETTINGS_PERMS.some(can));
const general = computed(() => SETTINGS_PERMS.filter((p) => p !== "repo.webhooks.read").some(can));
const section = computed(() => (String(route.name).startsWith("settings-hook") ? "hooks" : "general"));
const allowed = computed(() => (section.value === "hooks" ? can("repo.webhooks.read") : general.value));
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

<style scoped>
.settings-layout {
  display: grid;
  grid-template-columns: 200px minmax(0, 1fr);
  gap: var(--space-6);
  align-items: start;
}

.settings-nav {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.settings-nav a {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 6px var(--space-2);
  border-radius: var(--radius-default);
  color: var(--color-text-default);
  text-decoration: none;
}

.settings-nav a:hover {
  background: var(--color-surface-inset);
}

.settings-nav a.on {
  background: var(--color-surface-inset);
  box-shadow: inset 2px 0 0 var(--color-accent-border);
  font-weight: var(--font-weight-semibold);
}

.settings-main {
  max-width: 960px;
}

@media (max-width: 767.98px) {
  .settings-layout {
    grid-template-columns: 1fr;
  }

  .settings-nav {
    flex-direction: row;
    flex-wrap: wrap;
  }
}
</style>
