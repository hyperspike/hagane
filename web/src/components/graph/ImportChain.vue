<script setup lang="ts">
// A chain of imports between modules, one hop a line, each with the file
// and line whose import makes it.
import type { GraphCycleHop } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { blobLink, type RepoRef } from "@/lib/links";

defineProps<{ repo: RepoRef; gitRef: string; hops: GraphCycleHop[] }>();
</script>

<template>
  <ol class="hops">
    <li v-for="(h, j) in hops" :key="j" class="hop">
      <span class="mono small">{{ h.from }}</span>
      <span class="muted small via">
        <Icon name="arrow-right" :size="12" />imports
        <RouterLink :to="blobLink(repo, gitRef, h.file, h.line)" class="mono">{{ h.file }}<template v-if="h.line">:{{ h.line }}</template></RouterLink>
      </span>
      <span class="mono small">{{ h.to }}</span>
    </li>
  </ol>
</template>

<style scoped>
.hops {
  margin: 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 2px;
  max-width: 100%;
}

.hop {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.via {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}
</style>
