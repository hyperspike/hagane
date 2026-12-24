<script setup lang="ts">
// Finds another issue of the same owner, by words or by number, and gives
// it as the API names one. Search only finds what the viewer can see.
import { onScopeDispose, ref } from "vue";
import { api } from "@/api/client";
import Icon from "@/components/Icon.vue";
import { hitIcon, type IssueHit } from "@/lib/hits";
import type { RepoRef } from "@/lib/links";
import { call } from "@/lib/load";
import { parseRef, pickerQuery, type Named } from "@/lib/relations";

const props = defineProps<{ repo: RepoRef; id: string; label: string; busy?: boolean; exclude?: string[] }>();
const emit = defineEmits<{ pick: [n: Named] }>();
const text = ref("");
const hits = ref<IssueHit[]>([]);
let seq = 0;
let timer: ReturnType<typeof setTimeout> | undefined;
onScopeDispose(() => clearTimeout(timer));

const full = (h: IssueHit) => `${h.repository.owner}/${h.repository.name}`;
const here = (h: IssueHit) => full(h).toLowerCase() === `${props.repo.owner}/${props.repo.repo}`.toLowerCase();

function look() {
  const mine = ++seq;
  clearTimeout(timer);
  if (parseRef(text.value)) {
    hits.value = [];
    return;
  }
  timer = setTimeout(async () => {
    try {
      const r = await call(api.GET("/search/issues", { params: { query: { q: pickerQuery(props.repo.owner, text.value), limit: 8 } } }));
      if (mine === seq) hits.value = r.items.filter((h) => !h.pull_request && !props.exclude?.includes(`${full(h)}#${h.number}`));
    } catch {
      if (mine === seq) hits.value = []; // typing a number still works
    }
  }, 200);
}
function pick(n: Named) {
  emit("pick", n);
  text.value = "";
  hits.value = [];
}
function submit() {
  const n = parseRef(text.value);
  if (n) pick(n);
  else if (hits.value[0]) pick({ repository: full(hits.value[0]), number: hits.value[0].number });
}
</script>

<template>
  <form class="picker-form" @submit.prevent="submit">
    <div class="field-row">
      <label :for="id" class="sr-only">{{ label }}</label>
      <input :id="id" v-model="text" class="input input-small grow" :placeholder="'#number, owner/repo#number or words'" autocomplete="off" spellcheck="false" @input="look" @focus="look" />
      <button type="submit" class="btn btn-small" :disabled="busy || !text.trim()">Add</button>
    </div>
    <ul v-if="hits.length" class="hits" :aria-label="`Issues to add: ${label}`">
      <li v-for="h in hits" :key="h.id">
        <button type="button" class="hit small" :disabled="busy" @click="pick({ repository: full(h), number: h.number })">
          <Icon :name="hitIcon(h).name" :class="hitIcon(h).cls" :label="hitIcon(h).label" />
          <span class="title">{{ h.title }}</span>
          <span class="muted">{{ here(h) ? "" : full(h) }}#{{ h.number }}</span>
        </button>
      </li>
    </ul>
  </form>
</template>

<style scoped>
.picker-form {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.field-row {
  display: flex;
  gap: var(--space-2);
}

.grow {
  flex: 1;
  min-width: 0;
}

.hits {
  margin: 0;
  padding: 0;
  list-style: none;
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
}

.hit {
  display: flex;
  gap: var(--space-2);
  align-items: center;
  width: 100%;
  padding: var(--space-1) var(--space-2);
  border: 0;
  background: none;
  color: inherit;
  text-align: left;
  cursor: pointer;
}

.hit:hover,
.hit:focus-visible {
  background: var(--color-surface-inset);
}

.title {
  flex: 1;
  min-width: 0;
  overflow-wrap: anywhere;
}
</style>
