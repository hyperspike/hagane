<script setup lang="ts">
// Edges between communities that rarely connect: worth a look, since they
// are often a layer reaching where it shouldn't.
import type { GraphSurprise } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { blobLink, graphNodeLink, type RepoRef } from "@/lib/links";

defineProps<{ repo: RepoRef; gitRef: string; surprises: GraphSurprise[] }>();
</script>

<template>
  <section class="box" aria-labelledby="graph-surprises-h">
    <header class="box-header">
      <Icon name="zap" class="secondary" />
      <h2 id="graph-surprises-h" class="h">Surprising connections</h2>
    </header>
    <ul class="list">
      <li v-for="(s, i) in surprises" :key="i" class="box-row surprise">
        <div class="edge">
          <RouterLink :to="graphNodeLink(repo, s.src.key, gitRef)" class="end mono small ellipsis" :title="`${s.src.kind} in ${s.src.community_label}`">{{ s.src.file }}</RouterLink>
          <span class="muted small via"><Icon name="arrow-right" :size="12" />{{ s.edge_kind }}</span>
          <RouterLink :to="graphNodeLink(repo, s.dst.key, gitRef)" class="end mono small ellipsis" :title="`${s.dst.kind} in ${s.dst.community_label}`">{{ s.dst.file }}</RouterLink>
        </div>
        <p class="why">{{ s.why }}</p>
        <RouterLink :to="blobLink(repo, gitRef, s.file, s.line)" class="muted small mono">{{ s.file }}<template v-if="s.line">:{{ s.line }}</template></RouterLink>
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

.surprise {
  flex-direction: column;
  align-items: flex-start;
  gap: 4px;
}

.edge {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  max-width: 100%;
}

.end {
  max-width: 40ch;
}

.via {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.why {
  margin: 0;
}
</style>
