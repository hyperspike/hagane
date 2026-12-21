<script setup lang="ts">
// The 49px chrome bar: the brand, and Sign in or the user's menu.
import UserMenu from "./UserMenu.vue";
</script>

<template>
  <header class="app-header">
    <nav class="inner" aria-label="Main">
      <RouterLink to="/" class="brand" aria-label="Hagane home">
        <img src="/favicon.svg" alt="" width="26" height="26" />
        <span class="name">Hagane</span>
      </RouterLink>
      <span class="spacer" />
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
</style>
