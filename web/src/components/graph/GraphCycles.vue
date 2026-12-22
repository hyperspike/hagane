<script setup lang="ts">
// Import cycles, largest first: each as one loop through its modules, with
// the import that makes each hop.
import type { GraphCycle } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { plural } from "@/lib/format";
import { blobLink, type RepoRef } from "@/lib/links";

defineProps<{ repo: RepoRef; gitRef: string; cycles: GraphCycle[]; total: number }>();
</script>

<template>
  <section class="box" aria-labelledby="graph-cycles-h">
    <header class="box-header">
      <Icon name="iterations" class="secondary" />
      <h2 id="graph-cycles-h" class="h">Import cycles</h2>
      <span class="counter">{{ total }}</span>
      <span v-if="total > cycles.length" class="muted small">the largest {{ cycles.length }} shown</span>
    </header>
    <ul class="list">
      <li v-for="(c, i) in cycles" :key="i" class="box-row cycle">
        <span class="muted small">{{ plural(c.members.length, "module") }}</span>
        <ol class="hops">
          <li v-for="(h, j) in c.path" :key="j" class="hop">
            <span class="mono small">{{ h.from }}</span>
            <span class="muted small via">
              <Icon name="arrow-right" :size="12" />imports
              <RouterLink :to="blobLink(repo, gitRef, h.file, h.line)" class="mono">{{ h.file }}<template v-if="h.line">:{{ h.line }}</template></RouterLink>
            </span>
            <span class="mono small">{{ h.to }}</span>
          </li>
        </ol>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.cycle {
  flex-direction: column;
  align-items: flex-start;
  gap: 4px;
}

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
