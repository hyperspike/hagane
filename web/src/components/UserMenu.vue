<script setup lang="ts">
// The header's right side: Sign in, or the signed-in user's menu.
import { computed, nextTick, onBeforeUnmount, ref, watch } from "vue";
import { useRoute } from "vue-router";
import { myEnterprise } from "@/lib/enterprise";
import { session, signOut } from "@/lib/session";
import Avatar from "./Avatar.vue";
import Icon from "./Icon.vue";

const route = useRoute();
const open = ref(false);
const root = ref<HTMLElement>();
const signingOut = ref(false);
const loginLink = computed(() => ({ name: "login", query: route.name === "login" ? route.query : { return_to: route.fullPath } }));

function onDoc(e: MouseEvent) {
  if (root.value && !root.value.contains(e.target as Node)) open.value = false;
}
function onKey(e: KeyboardEvent) {
  if (e.key === "Escape") open.value = false;
}
watch(open, async (o) => {
  if (o) {
    document.addEventListener("mousedown", onDoc);
    document.addEventListener("keydown", onKey);
    await nextTick();
    root.value?.querySelector<HTMLElement>("[role=menuitem]")?.focus();
  } else {
    document.removeEventListener("mousedown", onDoc);
    document.removeEventListener("keydown", onKey);
  }
});
watch(() => route.fullPath, () => (open.value = false));
onBeforeUnmount(() => (open.value = false));

async function out() {
  signingOut.value = true;
  await signOut();
}
</script>

<template>
  <div v-if="session.user" ref="root" class="user-menu">
    <button type="button" class="trigger" :aria-expanded="open" aria-haspopup="true" :aria-label="`Account: ${session.user.login}`" @click="open = !open">
      <Avatar :name="session.user.login" :src="session.user.avatar_url" :size="24" />
      <Icon name="chevron-down" :size="12" />
    </button>
    <div v-if="open" class="menu" role="menu">
      <div class="who">
        Signed in as <span class="strong">{{ session.user.login }}</span>
        <div v-if="session.user.display_name" class="muted ellipsis">{{ session.user.display_name }}</div>
      </div>
      <RouterLink :to="`/${session.user.login}`" role="menuitem" class="item">Your profile</RouterLink>
      <RouterLink :to="{ name: 'approvals' }" role="menuitem" class="item">Approvals</RouterLink>
      <RouterLink v-if="session.user.kind === 'user'" :to="{ name: 'user-keys' }" role="menuitem" class="item">SSH and GPG keys</RouterLink>
      <RouterLink v-if="session.user.kind === 'user'" :to="{ name: 'user-tokens' }" role="menuitem" class="item">API tokens</RouterLink>
      <RouterLink v-if="session.user.kind === 'user'" :to="{ name: 'user-git' }" role="menuitem" class="item">Git over HTTPS</RouterLink>
      <RouterLink v-if="session.user.kind === 'user'" :to="{ name: 'user-email' }" role="menuitem" class="item">Email notifications</RouterLink>
      <RouterLink v-if="myEnterprise" :to="{ name: 'enterprise', params: { enterprise: myEnterprise } }" role="menuitem" class="item">Enterprise settings</RouterLink>
      <button type="button" role="menuitem" class="item" :disabled="signingOut" @click="out">
        {{ signingOut ? "Signing out…" : "Sign out" }}
      </button>
    </div>
  </div>
  <RouterLink v-else-if="session.user === null && route.name !== 'login'" :to="loginLink" class="btn btn-small">Sign in</RouterLink>
</template>

<style scoped>
.user-menu {
  position: relative;
}

.trigger {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 4px 6px;
  background: none;
  border: 0;
  border-radius: var(--radius-default);
  color: var(--color-text-default);
  cursor: pointer;
}

.trigger:hover,
.trigger[aria-expanded="true"] {
  background: var(--color-surface-box-header);
}

.menu {
  position: absolute;
  z-index: 30;
  right: 0;
  top: calc(100% + 4px);
  min-width: 200px;
  max-width: calc(100vw - 16px);
  padding: var(--space-1) 0;
  background: var(--color-surface-page);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  box-shadow: var(--shadow-popover);
}

.who {
  padding: var(--space-2) var(--space-3);
  border-bottom: var(--border-width) solid var(--color-border-default);
  margin-bottom: var(--space-1);
}

.item {
  display: block;
  width: 100%;
  padding: 6px var(--space-3);
  background: none;
  border: 0;
  text-align: left;
  font: inherit;
  color: var(--color-text-default);
  cursor: pointer;
}

.item:hover,
a.item:hover {
  text-decoration: none;
}

.item:hover,
.item:focus-visible {
  background: var(--color-surface-box-header);
}
</style>
