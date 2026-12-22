<script setup lang="ts">
import type { RouteLocationRaw } from "vue-router";
// Import cycles, largest first: each as one loop through its modules, with
// the import that makes each hop.
import type { GraphCycle } from "@/api/types";
import Icon from "@/components/Icon.vue";
import ImportChain from "@/components/graph/ImportChain.vue";
import { plural } from "@/lib/format";
import type { RepoRef } from "@/lib/links";

defineProps<{ repo: RepoRef; gitRef: string; more?: RouteLocationRaw | undefined; cycles: GraphCycle[]; total: number }>();
</script>

<template>
  <section class="box" aria-labelledby="graph-cycles-h">
    <header class="box-header">
      <Icon name="iterations" class="secondary" />
      <h2 id="graph-cycles-h" class="h">Import cycles</h2>
      <span class="counter">{{ total }}</span>
      <span v-if="total > cycles.length" class="muted small">the largest {{ cycles.length }} shown</span>
      <RouterLink v-if="more" :to="more" class="more small">Show all</RouterLink>
    </header>
    <ul class="list">
      <li v-for="(c, i) in cycles" :key="i" class="box-row cycle">
        <span class="muted small">{{ plural(c.members.length, "module") }}</span>
        <ImportChain :repo="repo" :git-ref="gitRef" :hops="c.path" />
      </li>
    </ul>
  </section>
</template>

<style scoped>
.more {
  margin-left: auto;
}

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

</style>
