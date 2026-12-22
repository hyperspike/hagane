<script setup lang="ts">
import type { RouteLocationRaw } from "vue-router";
// The graph's communities, largest first: clusters of code that is densely
// connected within and sparsely without, with a bar for their size.
import { computed } from "vue";
import type { GraphCommunity } from "@/api/types";
import { communityAnchor, formatCount, share } from "@/lib/graph";
import { plural } from "@/lib/format";
import { graphCommunityLink, treeLink, type RepoRef } from "@/lib/links";

const props = defineProps<{ repo: RepoRef; gitRef: string; more?: RouteLocationRaw | undefined; communities: GraphCommunity[]; pending: boolean }>();
const largest = computed(() => Math.max(0, ...props.communities.map((c) => c.size)));
</script>

<template>
  <section class="box" aria-labelledby="graph-communities-h">
    <header class="box-header">
      <h2 id="graph-communities-h" class="h">Communities</h2>
      <span v-if="communities.length && !more" class="counter">{{ communities.length }}</span>
      <RouterLink v-if="more" :to="more" class="more small">Show all</RouterLink>
    </header>
    <p v-if="!communities.length" class="box-empty">{{ pending ? "Communities are found once the graph's analytics have run." : "No communities found." }}</p>
    <ul v-else class="list">
      <li v-for="c in communities" :id="communityAnchor(c.id)" :key="c.id" class="box-row community">
        <div class="what">
          <RouterLink :to="graphCommunityLink(repo, c.id, gitRef)" class="label ellipsis" :title="c.label">{{ c.label }}</RouterLink>
          <RouterLink :to="treeLink(repo, gitRef, c.directory)" class="muted small mono ellipsis">{{ c.directory || "/" }}</RouterLink>
        </div>
        <div class="size">
          <span class="bar" aria-hidden="true"><span class="fill" :style="{ width: `${share(c.size, largest)}%` }" /></span>
          <span class="muted small nowrap">{{ formatCount(c.size) }} nodes · {{ plural(c.files, "file") }}</span>
        </div>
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

.community:target {
  background: var(--color-accent-bg);
}

.what {
  display: flex;
  flex-direction: column;
  flex: 1;
  min-width: 0;
}

.label {
  font-weight: var(--font-weight-medium);
}

.size {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 4px;
  width: 200px;
  flex: none;
}

.nowrap {
  white-space: nowrap;
}

.bar {
  display: block;
  width: 100%;
  height: 6px;
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
  overflow: hidden;
}

.fill {
  display: block;
  height: 100%;
  background: var(--color-accent-border);
}

@media (max-width: 640px) {
  .size {
    width: 110px;
  }
}
</style>
