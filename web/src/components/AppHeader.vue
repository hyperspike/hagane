<script setup lang="ts">
// The 49px chrome bar: the brand, search, your inbox, agents' requests
// waiting on you, and Sign in or the user's menu.
import { onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import Icon from "./Icon.vue";
import UserMenu from "./UserMenu.vue";
import { pending, refreshPending } from "@/lib/approvalCount";
import { queryParam } from "@/lib/graphref";
import { refreshUnread, unread } from "@/lib/notifications";
import { searchLink, type SearchType } from "@/lib/links";
import { session } from "@/lib/session";
import { t } from "@/lib/i18n";

const route = useRoute();
const router = useRouter();
watch([() => route.fullPath, () => session.user?.login], () => {
  void refreshPending();
  void refreshUnread();
}, { immediate: true });
// And each minute, and when the tab comes back into view.
let poll: ReturnType<typeof setInterval> | undefined;
const visible = () => {
  if (document.visibilityState === "visible") void refreshUnread();
};
onMounted(() => {
  poll = setInterval(visible, 60_000);
  document.addEventListener("visibilitychange", visible);
});
onBeforeUnmount(() => {
  clearInterval(poll);
  document.removeEventListener("visibilitychange", visible);
});

// Search from anywhere: on the search page it keeps the tab shown, and
// shows what was asked. "/" focuses it, as on most forges.
const onSearch = () => route.name === "search";
const text = ref("");
watch(() => (onSearch() ? queryParam(route.query.q) : ""), (q) => (text.value = q), { immediate: true });
const box = ref<HTMLInputElement>();
function search() {
  const q = text.value.trim();
  if (!q) return;
  const type = onSearch() ? (queryParam(route.query.type) as SearchType) || "issues" : "issues";
  void router.push(searchLink(q, type, onSearch() && queryParam(route.query.mode) === "meaning"));
  box.value?.blur();
}
function slash(e: KeyboardEvent) {
  if (e.key !== "/" || e.ctrlKey || e.metaKey || e.altKey) return;
  const t = e.target as HTMLElement | null;
  if (t && (t.isContentEditable || ["INPUT", "TEXTAREA", "SELECT"].includes(t.tagName))) return;
  if (!box.value || box.value.offsetParent === null) return;
  e.preventDefault();
  box.value.focus();
}
onMounted(() => window.addEventListener("keydown", slash));
onBeforeUnmount(() => window.removeEventListener("keydown", slash));
</script>

<template>
  <header class="app-header">
    <nav class="inner" :aria-label="t('app.nav')">
      <RouterLink to="/" class="brand" :aria-label="t('app.home')">
        <svg viewBox="0 0 32 32" width="26" height="26" aria-hidden="true"><rect width="32" height="32" rx="6" fill="var(--color-logo-bg)" /><path d="M9 7h4v7h6V7h4v18h-4v-7h-6v7H9z" fill="#fff" /></svg>
        <span class="name">{{ t("app.name") }}</span>
      </RouterLink>
      <span class="spacer" />
      <form class="search" role="search" @submit.prevent="search">
        <label for="header-q" class="sr-only">{{ t("app.search.label") }}</label>
        <Icon name="search" class="glass" />
        <input id="header-q" ref="box" v-model="text" class="input" type="search" :placeholder="t('app.search')" autocomplete="off" maxlength="256" aria-keyshortcuts="/" />
      </form>
      <RouterLink :to="searchLink('')" class="search-link" :aria-label="t('app.search')"><Icon name="search" /></RouterLink>
      <RouterLink v-if="session.user" :to="{ name: 'chat' }" class="waiting" :aria-label="t('app.chat')"><Icon name="comment-discussion" /></RouterLink>
      <RouterLink v-if="session.user" :to="{ name: 'inbox' }" class="waiting" :aria-label="unread.count ? t('app.notifications.unread', { count: `${unread.count}${unread.more ? '+' : ''}` }) : t('app.notifications')">
        <Icon name="bell" /><span v-if="unread.count" class="count">{{ unread.count }}{{ unread.more ? "+" : "" }}</span>
      </RouterLink>
      <RouterLink
        v-if="session.user?.kind === 'user' && pending.count"
        :to="{ name: 'approvals' }"
        class="waiting"
        :aria-label="t('app.approvals.waiting', { count: pending.more ? `${pending.count}+` : pending.count })"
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

.search {
  position: relative;
  width: 280px;
  min-width: 0;
}

.search .input {
  width: 100%;
  height: var(--control-height-small);
  padding-left: 28px;
  background: var(--color-surface-inset);
}

.glass {
  position: absolute;
  left: 8px;
  top: 50%;
  transform: translateY(-50%);
  color: var(--color-text-muted);
  pointer-events: none;
}

.search-link {
  display: none;
  padding: 4px 6px;
  border-radius: var(--radius-default);
  color: var(--color-text-default);
}

.search-link:hover {
  background: var(--color-surface-inset);
}

@media (max-width: 767.98px) {
  .search {
    display: none;
  }

  .search-link {
    display: inline-flex;
  }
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
