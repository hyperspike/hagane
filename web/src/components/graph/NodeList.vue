<script setup lang="ts">
// Graph nodes as rows: kind, name (to its symbol page), where it is, and
// a slot at the end of each row for what the list is about.
import type { GraphNode } from "@/api/types";
import { kindLabel } from "@/lib/graph";
import { blobLink, graphNodeLink, type RepoRef } from "@/lib/links";

defineProps<{ repo: RepoRef; gitRef: string; nodes: GraphNode[] }>();
defineSlots<{ default?(p: { node: GraphNode; index: number }): unknown }>();
</script>

<template>
  <ul class="node-list">
    <li v-for="(n, i) in nodes" :key="n.key" class="box-row node-row">
      <span class="tag tag-outline kind">{{ kindLabel(n.kind) }}</span>
      <div class="what">
        <RouterLink :to="graphNodeLink(repo, n.key, gitRef)" class="name ellipsis" :title="n.qualified_name || n.name">{{ n.name }}</RouterLink>
        <RouterLink v-if="n.file" :to="blobLink(repo, gitRef, n.file, n.start_line)" class="muted small mono ellipsis">
          {{ n.file }}<template v-if="n.start_line">:{{ n.start_line }}</template>
        </RouterLink>
      </div>
      <span class="end"><slot :node="n" :index="i" /></span>
    </li>
  </ul>
</template>

<style scoped>
.node-list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.node-row {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  min-width: 0;
}

.kind {
  flex: none;
  min-width: 72px;
  justify-content: center;
}

.what {
  display: flex;
  flex-direction: column;
  min-width: 0;
  flex: 1;
}

.name {
  font-weight: var(--font-weight-medium);
}

.end {
  flex: none;
  display: inline-flex;
  align-items: center;
  gap: var(--space-2);
}
</style>
