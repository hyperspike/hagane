<script setup lang="ts">
// The branch picker: a button that opens a filterable list of branches,
// each a link to the same page at that branch.
import { computed, nextTick, onBeforeUnmount, ref, watch } from "vue";
import type { RouteLocationRaw } from "vue-router";
import { api } from "@/api/client";
import type { Branch } from "@/api/types";
import type { RepoRef } from "@/lib/links";
import { call } from "@/lib/load";
import { refLabel } from "@/lib/repo";
import Icon from "./Icon.vue";

const props = defineProps<{ repo: RepoRef; current: string; to: (ref: string) => RouteLocationRaw }>();

const open = ref(false);
const filter = ref("");
const branches = ref<Branch[] | undefined>();
const failed = ref(false);
const root = ref<HTMLElement>();
const input = ref<HTMLInputElement>();
const listId = `refs-${Math.random().toString(36).slice(2)}`;

const shown = computed(() => {
  const f = filter.value.trim().toLowerCase();
  return (branches.value ?? []).filter((b) => b.name.toLowerCase().includes(f));
});

async function load() {
  if (branches.value || failed.value) return;
  try {
    const page = await call(
      api.GET("/repos/{owner}/{repo}/branches", { params: { path: { owner: props.repo.owner, repo: props.repo.repo }, query: { limit: 100 } } }),
    );
    branches.value = page.items;
  } catch {
    failed.value = true;
  }
}

function toggle() {
  open.value = !open.value;
}

function onDoc(e: MouseEvent) {
  if (root.value && !root.value.contains(e.target as Node)) open.value = false;
}

function onKey(e: KeyboardEvent) {
  if (e.key === "Escape") open.value = false;
}

watch(open, async (o) => {
  if (o) {
    filter.value = "";
    document.addEventListener("mousedown", onDoc);
    document.addEventListener("keydown", onKey);
    void load();
    await nextTick();
    input.value?.focus();
  } else {
    document.removeEventListener("mousedown", onDoc);
    document.removeEventListener("keydown", onKey);
  }
});
watch(() => props.repo, () => {
  branches.value = undefined;
  failed.value = false;
});
onBeforeUnmount(() => (open.value = false));
</script>

<template>
  <div ref="root" class="ref-selector">
    <button type="button" class="btn" :aria-expanded="open" :aria-controls="listId" @click="toggle">
      <Icon name="git-branch" />
      <span class="current ellipsis">{{ refLabel(current) }}</span>
      <Icon name="chevron-down" :size="12" />
    </button>
    <div v-if="open" :id="listId" class="menu" role="dialog" aria-label="Switch branch">
      <div class="menu-head">
        <input ref="input" v-model="filter" class="input filter" type="search" placeholder="Filter branches" aria-label="Filter branches" />
      </div>
      <div v-if="failed" class="note">Couldn't load the branches.</div>
      <div v-else-if="!branches" class="note">Loading…</div>
      <div v-else-if="shown.length === 0" class="note">Nothing to show</div>
      <ul v-else class="items">
        <li v-for="b in shown" :key="b.name">
          <RouterLink :to="to(b.name)" class="item" :aria-current="b.name === current ? 'true' : undefined" @click="open = false">
            <Icon :name="b.name === current ? 'check' : 'git-branch'" :class="{ hidden: b.name !== current }" />
            <span class="ellipsis">{{ b.name }}</span>
            <Icon v-if="b.protected" name="shield-lock" label="Protected" class="muted" />
          </RouterLink>
        </li>
      </ul>
    </div>
  </div>
</template>

<style scoped>
.ref-selector {
  position: relative;
}

.current {
  max-width: 220px;
}

.menu {
  position: absolute;
  z-index: 20;
  top: calc(100% + 4px);
  left: 0;
  width: 300px;
  max-width: calc(100vw - 16px);
  background: var(--color-surface-page);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  box-shadow: var(--shadow-popover);
}

.menu-head {
  padding: var(--space-2);
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.filter {
  width: 100%;
  height: 30px;
}

.items {
  list-style: none;
  margin: 0;
  padding: var(--space-1) 0;
  max-height: 320px;
  overflow-y: auto;
}

.item {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 6px 12px;
  color: var(--color-text-default);
}

.item:hover,
.item:focus-visible {
  background: var(--color-surface-box-header);
  text-decoration: none;
}

.hidden {
  visibility: hidden;
}

.note {
  padding: var(--space-3);
  color: var(--color-text-muted);
}
</style>
