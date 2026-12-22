<script setup lang="ts">
// A text field that suggests graph nodes as you type (findGraphNodes):
// picking one sets the field to its key. Typed text stands too, as a key
// or a name only one node has.
import { onBeforeUnmount, ref, watch } from "vue";
import { api } from "@/api/client";
import type { GraphNode } from "@/api/types";
import { kindLabel } from "@/lib/graph";
import type { RepoRef } from "@/lib/links";
import { call } from "@/lib/load";

const props = defineProps<{ repo: RepoRef; gitRef: string; label: string; placeholder?: string }>();
const model = defineModel<string>({ required: true });

const open = ref(false);
const items = ref<GraphNode[]>([]);
const active = ref(-1);
const id = `picker-${Math.random().toString(36).slice(2)}`;
let timer: ReturnType<typeof setTimeout> | undefined;
let seq = 0;

async function suggest(q: string) {
  const mine = ++seq;
  if (q.trim().length < 2) {
    items.value = [];
    return;
  }
  try {
    const r = await call(api.GET("/repos/{owner}/{repo}/graph/nodes", { params: { path: props.repo, query: { ref: props.gitRef, q: q.trim(), limit: 8 } } }));
    if (mine === seq) {
      items.value = r.nodes;
      active.value = -1;
    }
  } catch {
    if (mine === seq) items.value = [];
  }
}

function onInput(e: Event) {
  model.value = (e.target as HTMLInputElement).value;
  open.value = true;
  clearTimeout(timer);
  timer = setTimeout(() => void suggest(model.value), 180);
}

function pick(n: GraphNode) {
  model.value = n.key;
  open.value = false;
}

function onKey(e: KeyboardEvent) {
  if (!open.value || !items.value.length) return;
  if (e.key === "ArrowDown") {
    active.value = (active.value + 1) % items.value.length;
    e.preventDefault();
  } else if (e.key === "ArrowUp") {
    active.value = (active.value - 1 + items.value.length) % items.value.length;
    e.preventDefault();
  } else if (e.key === "Enter" && active.value >= 0) {
    pick(items.value[active.value]!);
    e.preventDefault();
  } else if (e.key === "Escape") {
    open.value = false;
  }
}

watch(() => props.gitRef, () => (items.value = []));
onBeforeUnmount(() => clearTimeout(timer));
</script>

<template>
  <div class="picker">
    <label :for="`${id}-in`" class="small strong">{{ label }}</label>
    <input
      :id="`${id}-in`"
      :value="model"
      class="input mono"
      type="text"
      role="combobox"
      autocomplete="off"
      :placeholder="placeholder"
      :aria-expanded="open && items.length > 0"
      :aria-controls="`${id}-list`"
      :aria-activedescendant="active >= 0 ? `${id}-${active}` : undefined"
      required
      maxlength="255"
      @input="onInput"
      @keydown="onKey"
      @focus="open = true"
      @blur="open = false"
    />
    <ul v-if="open && items.length" :id="`${id}-list`" class="menu" role="listbox" :aria-label="`${label} suggestions`">
      <li
        v-for="(n, i) in items"
        :id="`${id}-${i}`"
        :key="n.key"
        role="option"
        class="option"
        :aria-selected="i === active"
        @mousedown.prevent="pick(n)"
      >
        <span class="tag tag-outline">{{ kindLabel(n.kind) }}</span>
        <span class="name ellipsis">{{ n.name }}</span>
        <span class="muted small mono ellipsis file">{{ n.file }}</span>
      </li>
    </ul>
  </div>
</template>

<style scoped>
.picker {
  position: relative;
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.strong {
  font-weight: var(--font-weight-semibold);
}

.menu {
  position: absolute;
  z-index: 20;
  top: 100%;
  left: 0;
  right: 0;
  margin: 4px 0 0;
  padding: var(--space-1) 0;
  list-style: none;
  background: var(--color-surface-page);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  box-shadow: var(--shadow-popover);
}

.option {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 6px 10px;
  cursor: pointer;
  min-width: 0;
}

.option[aria-selected="true"],
.option:hover {
  background: var(--color-surface-box-header);
}

.name {
  font-weight: var(--font-weight-medium);
  flex: none;
  max-width: 50%;
}

.file {
  min-width: 0;
}
</style>
