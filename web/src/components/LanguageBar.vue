<script setup lang="ts">
// A repo's languages at a ref, for its home page: a bar, then the names.
import { computed } from "vue";
import { api } from "@/api/client";
import type { RepoRef } from "@/lib/links";
import { percent, slices } from "@/lib/languages";
import { call, useLoad } from "@/lib/load";

const props = defineProps<{ repo: RepoRef; gitRef: string }>();
const langs = useLoad(
  () => [props.repo, props.gitRef],
  () => call(api.GET("/repos/{owner}/{repo}/languages", { params: { path: props.repo, query: { ref: props.gitRef } } })),
);
const parts = computed(() => slices(langs.data?.languages ?? []));
</script>

<template>
  <section v-if="parts.length" class="langs" aria-label="Languages">
    <div class="bar" aria-hidden="true">
      <span v-for="p in parts" :key="p.name" class="part" :style="{ width: `${p.percent}%`, background: p.color }" />
    </div>
    <ul class="names">
      <li v-for="p in parts" :key="p.name" class="name">
        <span class="dot" :style="{ background: p.color }" aria-hidden="true" />
        <span class="strong">{{ p.name }}</span>
        <span class="muted">{{ percent(p.percent) }}</span>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.langs {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.bar {
  display: flex;
  height: 8px;
  overflow: hidden;
  border-radius: 4px;
  background: var(--color-surface-inset);
}

.part + .part {
  margin-left: 2px;
}

.names {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1) var(--space-4);
  margin: 0;
  padding: 0;
  list-style: none;
  font-size: var(--font-size-ui-sm);
}

.name {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
}
</style>
