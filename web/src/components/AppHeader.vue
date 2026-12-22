<script setup lang="ts">
// The 49px chrome bar: the brand, agents' requests waiting on you, and
// Sign in or the user's menu.
import { watch } from "vue";
import { useRoute } from "vue-router";
import Icon from "./Icon.vue";
import UserMenu from "./UserMenu.vue";
import { pending, refreshPending } from "@/lib/approvalCount";
import { session } from "@/lib/session";

const route = useRoute();
watch([() => route.fullPath, () => session.user?.login], () => void refreshPending(), { immediate: true });
</script>

<template>
  <header class="app-header">
    <nav class="inner" aria-label="Main">
      <RouterLink to="/" class="brand" aria-label="Hagane home">
        <img src="/favicon.svg" alt="" width="26" height="26" />
        <span class="name">Hagane</span>
      </RouterLink>
      <span class="spacer" />
      <RouterLink
        v-if="session.user?.kind === 'user' && pending.count"
        :to="{ name: 'approvals' }"
        class="waiting"
        :aria-label="`${pending.count}${pending.more ? '+' : ''} agent request${pending.count === 1 ? '' : 's'} waiting for you`"
      >
        <Icon name="inbox" /><span class="count">{{ pending.count }}{{ pending.more ? "+" : "" }}</span>
      </RouterLink>
      <UserMenu />
    </nav>
  </header>
</template>

<style scoped>
.app-header {
  height: var(--layout-header-height);
  background: var(--color-surface-chrome);
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.inner {
  height: 100%;
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 0 10px;
}

.brand {
  display: inline-flex;
  align-items: center;
  gap: var(--space-2);
  padding: 3px 13px 3px 6px;
  color: var(--color-text-default);
  font-weight: var(--font-weight-semibold);
}

.brand:hover {
  text-decoration: none;
}

.waiting {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 3px 8px;
  border-radius: var(--radius-default);
  color: var(--color-text-default);
}

.waiting:hover {
  background: var(--color-surface-inset);
  text-decoration: none;
}

.count {
  min-width: 18px;
  padding: 0 5px;
  border-radius: 999px;
  background: var(--color-accent-bg);
  color: var(--color-text-on-accent);
  font-size: var(--font-size-small);
  font-weight: var(--font-weight-semibold);
  line-height: 18px;
  text-align: center;
}
</style>
