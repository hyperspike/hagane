<script setup lang="ts">
// One group of a symbol page's neighbours: the nodes at the other end of
// its edges of one kind and direction ("Called by"), each a link to its own
// page, with where it is and where the edge is made.
import type { GraphNeighbor } from "@/api/types";
import { kindLabel, type NeighborGroup } from "@/lib/graph";
import { blobLink, graphNodeLink, type RepoRef } from "@/lib/links";

const props = defineProps<{ repo: RepoRef; gitRef: string; group: NeighborGroup<GraphNeighbor>; nodeFile: string }>();

// An edge is made in its source's file: the page's node for outgoing
// edges, the neighbour for incoming ones.
const edgeFile = (n: GraphNeighbor) => (n.direction === "out" ? props.nodeFile : n.node.file);
</script>

<template>
  <section class="box" :aria-labelledby="`group-${group.id}`">
    <header class="box-header">
      <h2 :id="`group-${group.id}`" class="h">{{ group.label }}</h2>
      <span class="counter">{{ group.items.length }}</span>
    </header>
    <ul class="list">
      <li v-for="(n, i) in group.items" :key="`${n.node.key}-${i}`" class="box-row">
        <span class="tag tag-outline kind">{{ kindLabel(n.node.kind) }}</span>
        <span class="who">
          <RouterLink :to="graphNodeLink(repo, n.node.key, gitRef)" class="strong ellipsis" :title="n.node.qualified_name || n.node.name">{{ n.node.name }}</RouterLink>
          <RouterLink :to="blobLink(repo, gitRef, n.node.file, n.node.start_line)" class="muted small mono ellipsis link-plain" :title="n.node.file">
            {{ n.node.file }}<template v-if="n.node.start_line">:{{ n.node.start_line }}</template>
          </RouterLink>
        </span>
        <span class="spacer" />
        <span v-if="n.provenance !== 'extracted'" class="tag tag-outline small" :title="n.provenance === 'inferred' ? 'Deduced, such as a call through an interface' : 'One of several possible targets'">{{ n.provenance }}</span>
        <RouterLink v-if="n.line" :to="blobLink(repo, gitRef, edgeFile(n), n.line)" class="muted small mono" :title="`Where the edge is made: ${edgeFile(n)}:${n.line}`">L{{ n.line }}</RouterLink>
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

.kind {
  flex: none;
  min-width: 80px;
  justify-content: center;
}

.who {
  display: flex;
  flex-direction: column;
  min-width: 0;
}

.strong {
  font-weight: var(--font-weight-semibold);
}
</style>
