<script setup lang="ts">
import type { RouteLocationRaw } from "vue-router";
// The code most else depends on: each hub with its kind, where it is, its
// community and its hub score (PageRank, against the average node's 1).
import { computed } from "vue";
import type { GraphCommunity, GraphNode } from "@/api/types";
import { communitiesById, formatCount, hubScore, kindLabel } from "@/lib/graph";
import { blobLink, graphCommunityLink, graphNodeLink, type RepoRef } from "@/lib/links";

const props = defineProps<{ repo: RepoRef; gitRef: string; more?: RouteLocationRaw | undefined; hubs: GraphNode[]; communities: GraphCommunity[]; pending: boolean }>();
const byId = computed(() => communitiesById(props.communities));
</script>

<template>
  <section class="box" aria-labelledby="graph-hubs-h">
    <header class="box-header">
      <h2 id="graph-hubs-h" class="h">Hubs</h2>
      <span class="muted small">What most of the code depends on</span>
      <RouterLink v-if="more" :to="more" class="more small">Show all</RouterLink>
    </header>
    <p v-if="!hubs.length" class="box-empty">{{ pending ? "Hubs are found once the graph's analytics have run." : "No hubs: nothing here is depended on much." }}</p>
    <table v-else class="hubs">
      <caption class="sr-only">Hubs, most depended on first</caption>
      <thead>
        <tr class="muted small">
          <th scope="col">Name</th>
          <th scope="col" class="community hide-mobile">Community</th>
          <th scope="col" class="num" title="PageRank over dependency edges, against the average node's 1×">Hub score</th>
          <th scope="col" class="num hide-mobile">Edges</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="n in hubs" :key="n.key">
          <td>
            <div class="name-cell">
              <span class="tag tag-outline kind">{{ kindLabel(n.kind) }}</span>
              <span class="who">
                <RouterLink :to="graphNodeLink(repo, n.key, gitRef)" class="strong ellipsis" :title="n.qualified_name || n.name">{{ n.name }}</RouterLink>
                <RouterLink :to="blobLink(repo, gitRef, n.file, n.start_line)" class="muted small mono ellipsis link-plain" :title="n.file">{{ n.file }}<template v-if="n.start_line">:{{ n.start_line }}</template></RouterLink>
              </span>
            </div>
          </td>
          <td class="community hide-mobile">
            <RouterLink v-if="n.community !== undefined && byId.get(n.community)" :to="graphCommunityLink(repo, n.community, gitRef)" class="muted small ellipsis">{{ byId.get(n.community)!.directory }}</RouterLink>
          </td>
          <td class="num">{{ hubScore(n.hub_score) }}</td>
          <td class="num muted hide-mobile">{{ formatCount(n.degree) }}</td>
        </tr>
      </tbody>
    </table>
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

.hubs {
  width: 100%;
  border-collapse: collapse;
  table-layout: fixed;
}

.hubs th,
.hubs td {
  padding: 6px 10px;
  border-top: var(--border-width) solid var(--color-border-default);
  vertical-align: middle;
  text-align: left;
}

.hubs th {
  border-top: 0;
  font-weight: var(--font-weight-regular);
}

.name-cell {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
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

.community {
  width: 24%;
}

.hubs .num {
  width: 84px;
  text-align: right;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.strong {
  font-weight: var(--font-weight-semibold);
}
</style>
