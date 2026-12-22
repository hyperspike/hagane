<script setup lang="ts">
// The ref picker: a button that opens a filterable list of branches or
// tags (newest first, with their dates), each a link to the same page at
// that ref. Given the branches that have code graphs, it opens on those,
// with the commit each graph reflects and when it was built.
import { computed, nextTick, onBeforeUnmount, ref, watch } from "vue";
import type { RouteLocationRaw } from "vue-router";
import { api } from "@/api/client";
import type { Branch, GraphBranch, Tag } from "@/api/types";
import { shortSha } from "@/lib/format";
import type { RepoRef } from "@/lib/links";
import { call } from "@/lib/load";
import { refLabel } from "@/lib/repo";
import Icon from "./Icon.vue";
import RelTime from "./RelTime.vue";

const props = defineProps<{
  repo: RepoRef;
  current: string;
  to: (ref: string) => RouteLocationRaw;
  defaultBranch?: string | undefined;
  graphs?: GraphBranch[] | undefined;
}>();

type Kind = "graphs" | "branches" | "tags";
interface Item {
  name: string;
  protected?: boolean;
  created?: string;
  commit?: string;
  pending?: boolean;
}

const open = ref(false);
const kinds = computed<Kind[]>(() => (props.graphs ? ["graphs", "branches", "tags"] : ["branches", "tags"]));
const kind = ref<Kind>(props.graphs ? "graphs" : "branches");
const KIND_LABEL: Record<Kind, string> = { graphs: "Graphs", branches: "Branches", tags: "Tags" };
const filter = ref("");
const lists = ref<Partial<Record<Kind, Item[]>>>({});
const failed = ref<Partial<Record<Kind, boolean>>>({});
const root = ref<HTMLElement>();
const input = ref<HTMLInputElement>();
const listId = `refs-${Math.random().toString(36).slice(2)}`;

const items = computed<Item[] | undefined>(() =>
  kind.value === "graphs"
    ? props.graphs?.map((g) => ({ name: g.ref, created: g.updated_at, commit: g.commit_id, pending: g.analytics_pending }))
    : lists.value[kind.value],
);
const shown = computed(() => {
  const f = filter.value.trim().toLowerCase();
  return (items.value ?? []).filter((b) => b.name.toLowerCase().includes(f));
});
const isTag = computed(() => !!lists.value.tags?.some((t) => t.name === props.current));

async function load(k: Kind) {
  if (k === "graphs" || lists.value[k] || failed.value[k]) return;
  const path = { owner: props.repo.owner, repo: props.repo.repo };
  try {
    const page =
      k === "branches"
        ? await call(api.GET("/repos/{owner}/{repo}/branches", { params: { path, query: { limit: 100 } } }))
        : await call(api.GET("/repos/{owner}/{repo}/tags", { params: { path, query: { limit: 100 } } }));
    lists.value = { ...lists.value, [k]: (page.items as (Branch | Tag)[]).map((b) => ({
        name: b.name,
        ...("protected" in b ? { protected: b.protected } : {}),
        ...("created" in b && b.created ? { created: b.created } : {}),
      })) };
  } catch {
    failed.value = { ...failed.value, [k]: true };
  }
}

function pick(k: Kind) {
  kind.value = k;
  void load(k);
  input.value?.focus();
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
    void load(kind.value);
    await nextTick();
    input.value?.focus();
  } else {
    document.removeEventListener("mousedown", onDoc);
    document.removeEventListener("keydown", onKey);
  }
});
// The graph branches can arrive after the selector: open on them still.
watch(
  () => !!props.graphs,
  (has) => {
    if (!open.value) kind.value = has ? "graphs" : "branches";
  },
);
watch(() => props.repo, () => {
  lists.value = {};
  failed.value = {};
});
// Whether the button shows a tag needs the tag list: fetch it up front
// unless the ref is plainly the default branch or a commit id.
watch(
  () => [props.repo, props.current] as const,
  ([, cur]) => {
    if (cur !== props.defaultBranch && !/^[0-9a-f]{40}([0-9a-f]{24})?$/.test(cur)) void load("tags");
  },
  { immediate: true },
);
onBeforeUnmount(() => (open.value = false));
</script>

<template>
  <div ref="root" class="ref-selector">
    <button type="button" class="btn" :aria-expanded="open" :aria-controls="listId" @click="toggle">
      <Icon :name="isTag ? 'tag' : 'git-branch'" />
      <span class="current ellipsis">{{ refLabel(current) }}</span>
      <Icon name="chevron-down" :size="12" />
    </button>
    <div v-if="open" :id="listId" class="menu" role="dialog" aria-label="Switch branch or tag">
      <div class="menu-head">
        <input
          ref="input"
          v-model="filter"
          class="input filter"
          type="search"
          :placeholder="kind === 'tags' ? 'Filter tags' : 'Filter branches'"
          :aria-label="kind === 'tags' ? 'Filter tags' : 'Filter branches'"
        />
      </div>
      <div class="kinds" role="tablist" aria-label="Ref kind">
        <button
          v-for="k in kinds"
          :key="k"
          type="button"
          role="tab"
          class="kind"
          :aria-selected="kind === k"
          @click="pick(k)"
        >
          {{ KIND_LABEL[k] }}
        </button>
      </div>
      <div v-if="failed[kind]" class="note">Couldn't load the {{ kind }}.</div>
      <div v-else-if="!items" class="note">Loading…</div>
      <div v-else-if="shown.length === 0" class="note">{{ kind === "graphs" && !filter ? "No branch has a code graph yet." : "Nothing to show" }}</div>
      <ul v-else class="items" role="tabpanel">
        <li v-for="b in shown" :key="b.name">
          <RouterLink :to="to(b.name)" class="item" :aria-current="b.name === current ? 'true' : undefined" @click="open = false">
            <Icon name="check" :class="{ hidden: b.name !== current }" />
            <span class="ellipsis">{{ b.name }}</span>
            <Icon v-if="b.protected" name="shield-lock" label="Protected" class="muted" />
            <span v-if="b.commit" class="when muted small graph-meta">
              <Icon v-if="b.pending" name="clock" :size="12" label="Analytics pending" />
              <span class="sha">{{ shortSha(b.commit) }}</span>
              <RelTime v-if="b.created" :at="b.created" />
            </span>
            <RelTime v-else-if="b.created" :at="b.created" class="muted small when" />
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

.kinds {
  display: flex;
  gap: var(--space-1);
  padding: 0 var(--space-2);
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.kind {
  padding: 6px 10px;
  margin-bottom: -1px;
  background: none;
  border: 0;
  border-bottom: var(--border-tab-active) solid transparent;
  color: var(--color-text-muted);
  font: inherit;
  cursor: pointer;
}

.kind[aria-selected="true"] {
  color: var(--color-text-default);
  font-weight: var(--font-weight-semibold);
  border-bottom-color: var(--color-text-strong);
}

.hidden {
  visibility: hidden;
}

.note {
  padding: var(--space-3);
  color: var(--color-text-muted);
}
.when {
  margin-left: auto;
  flex-shrink: 0;
}

.graph-meta {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}
</style>
