<script setup lang="ts">
// Adds an item at the end of a lane: a draft from words, or an issue or
// pull request, named as owner/repo#123 or found by typing # and words.
// Search finds only what the person can read. In a lane of a board or a
// group, the item gets the lane's value in the same write, and in a cell
// of a board's swimlanes, the swimlane's too (also).
import { onScopeDispose, ref } from "vue";
import { api } from "@/api/client";
import type { ProjectField, ProjectItem } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { hitIcon, type IssueHit } from "@/lib/hits";
import { call } from "@/lib/load";
import { addItem, refusal, type ProjectAt } from "@/lib/projectCalls";
import type { LaneSpec } from "@/lib/projects";
import { parseRef } from "@/lib/relations";

const props = defineProps<{ at: ProjectAt; lane: LaneSpec; field?: ProjectField | undefined; id: string; also?: { field: string; value: unknown }[] | undefined }>();
const emit = defineEmits<{ added: [it: ProjectItem] }>();
const open = ref(false);
const text = ref("");
const busy = ref(false);
const error = ref("");
const hits = ref<IssueHit[]>([]);
let seq = 0;
let timer: ReturnType<typeof setTimeout> | undefined;
onScopeDispose(() => clearTimeout(timer));

const sets = () => [...(props.field && props.lane.value ? [{ field: props.field.id, value: props.lane.value as unknown }] : []), ...(props.also ?? [])];

function look() {
  const mine = ++seq;
  clearTimeout(timer);
  const words = text.value.trim();
  if (!words.startsWith("#") || /^#\d+$/.test(words) || words.length < 2) {
    hits.value = [];
    return;
  }
  timer = setTimeout(async () => {
    try {
      const r = await call(api.GET("/search/issues", { params: { query: { q: words.slice(1), limit: 8 } } }));
      if (mine === seq) hits.value = r.items;
    } catch {
      if (mine === seq) hits.value = [];
    }
  }, 200);
}

async function add(body: { repository?: string; number?: number; title?: string }) {
  busy.value = true;
  error.value = "";
  try {
    const it = await addItem(props.at, { ...body, ...(sets().length ? { fields: sets() } : {}) });
    emit("added", it);
    text.value = "";
    hits.value = [];
  } catch (e) {
    error.value = refusal(e);
  } finally {
    busy.value = false;
  }
}

function submit() {
  const words = text.value.trim();
  if (!words) return;
  const r = parseRef(words);
  if (r?.repository) return add({ repository: r.repository, number: r.number });
  if (words.startsWith("#")) {
    if (hits.value[0]) return add({ repository: `${hits.value[0].repository.owner}/${hits.value[0].repository.name}`, number: hits.value[0].number });
    error.value = "Name the issue as owner/repo#123, or pick one found.";
    return;
  }
  return add({ title: words });
}
</script>

<template>
  <div class="add-item">
    <button v-if="!open" type="button" class="link-button small" @click="open = true"><Icon name="plus" />Add item</button>
    <form v-else class="stack-tight" @submit.prevent="submit">
      <label :for="id" class="sr-only">Add an item{{ lane.name ? ` to ${lane.name}` : "" }}</label>
      <input
        :id="id"
        v-model="text"
        class="input input-small"
        placeholder="A draft's title, owner/repo#123, or # to find one"
        maxlength="256"
        autocomplete="off"
        autofocus
        @input="look"
        @keydown.escape="open = false"
      />
      <ul v-if="hits.length" class="hits" :aria-label="`Issues to add${lane.name ? ` to ${lane.name}` : ''}`">
        <li v-for="h in hits" :key="h.id">
          <button type="button" class="hit small" :disabled="busy" @click="add({ repository: `${h.repository.owner}/${h.repository.name}`, number: h.number })">
            <Icon :name="hitIcon(h).name" :class="hitIcon(h).cls" :label="hitIcon(h).label" />
            <span class="grow">{{ h.title }}</span>
            <span class="muted">{{ h.repository.owner }}/{{ h.repository.name }}#{{ h.number }}</span>
          </button>
        </li>
      </ul>
      <div class="field-row">
        <button type="submit" class="btn btn-small" :disabled="busy || !text.trim()">Add</button>
        <button type="button" class="btn btn-small" @click="((open = false), (error = ''))">Cancel</button>
      </div>
      <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    </form>
  </div>
</template>

<style scoped>
.add-item {
  padding: var(--space-2);
}

.stack-tight {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.link-button {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-secondary);
  cursor: pointer;
}

.link-button:hover {
  color: var(--color-text-link);
}

.hits {
  margin: 0;
  padding: 0;
  list-style: none;
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-box-body);
}

.hit {
  display: flex;
  gap: var(--space-2);
  align-items: center;
  width: 100%;
  padding: var(--space-1) var(--space-2);
  border: 0;
  background: none;
  text-align: left;
  cursor: pointer;
}

.hit:hover,
.hit:focus-visible {
  background: var(--color-surface-inset);
}

.grow {
  flex: 1;
  min-width: 0;
  overflow-wrap: anywhere;
}
</style>
