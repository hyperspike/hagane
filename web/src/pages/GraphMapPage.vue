<script setup lang="ts">
// The Graph tab's Map: the branch's whole graph drawn at its stored layout
// (getGraphLayout), and the same structure in text, its largest
// communities and the edges joining them (getGraphCommunityLinks). Picking
// a community fades the rest of the drawing. The whole graph can be
// downloaded from here too (exportGraph).
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import type { GraphLayoutNode } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import GraphCanvas from "@/components/graph/GraphCanvas.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphExport from "@/components/graph/GraphExport.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { formatCount, isNoGraph } from "@/lib/graph";
import { colourSlots } from "@/lib/graphmap";
import { useGraphRef } from "@/lib/graphref";
import { graphCommunityLink, graphMapLink, graphNodeLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const SIZES = [2000, 10000] as const;
const router = useRouter();
const { repoRef, repo, gitRef } = useGraphRef();
const limit = ref<(typeof SIZES)[number]>(2000);
const picked = ref<number>();
watch(gitRef, () => (picked.value = undefined));

const layout = useLoad(
  () => [repoRef.value, gitRef.value, limit.value],
  () => call(api.GET("/repos/{owner}/{repo}/graph/layout", { params: { path: repoRef.value, query: { ref: gitRef.value, limit: limit.value } } })),
);
const links = useLoad(
  () => [repoRef.value, gitRef.value],
  () => call(api.GET("/repos/{owner}/{repo}/graph/community-links", { params: { path: repoRef.value, query: { ref: gitRef.value, limit: 30 } } })),
);
const noGraph = computed(() => isNoGraph(layout.error));
// Colour follows the community, from the full list's order (largest
// first), so it's the same in the drawing, the legend and the table.
const slots = computed(() => colourSlots(links.data?.communities ?? layout.data?.communities ?? []));
const labels = computed(() => {
  const m = new Map<number, string>();
  for (const c of [...(layout.data?.communities ?? []), ...(links.data?.communities ?? [])]) m.set(c.id, c.label);
  return m;
});
const communityLabel = (id: number | undefined) => (id === undefined ? "" : (labels.value.get(id) ?? `Community ${id}`));
const legend = computed(() => [...slots.value.entries()].map(([id, slot]) => ({ id, slot, label: communityLabel(id) })));

// The table: each community with the ones it links to most, counting
// edges both ways (links come one direction at a time).
const rows = computed(() => {
  const l = links.data;
  if (!l) return [];
  return l.communities.map((c, i) => {
    const by = new Map<number, number>();
    for (const x of l.links) {
      const j = x.src === i ? x.dst : x.dst === i ? x.src : -1;
      if (j >= 0) by.set(j, (by.get(j) ?? 0) + x.edges);
    }
    const out = [...by.entries()]
      .sort((a, b) => b[1] - a[1] || a[0] - b[0])
      .slice(0, 3)
      .map(([j, edges]) => ({ id: l.communities[j]!.id, label: l.communities[j]!.label, edges }));
    return { c, slot: slots.value.get(c.id), out };
  });
});
const pick = (id: number) => (picked.value = picked.value === id ? undefined : id);
const open = (n: GraphLayoutNode) => void router.push(graphNodeLink(repoRef.value, n.key, gitRef.value));
</script>

<template>
  <div class="container page stack">
    <GraphNav :repo="repoRef" :git-ref="gitRef" :default-branch="repo.data?.default_branch" page="map" :to="(r) => graphMapLink(repoRef, r)" />

    <GraphEmpty v-if="noGraph" :branch="gitRef" />
    <ErrorState v-else-if="layout.error" :error="layout.error" />
    <Loading v-else-if="layout.loading && !layout.data" />
    <template v-else-if="layout.data">
      <div class="toolbar">
        <fieldset class="sizes">
          <legend class="small muted">Draw</legend>
          <label v-for="s in SIZES" :key="s" class="small">
            <input v-model="limit" type="radio" name="map-size" :value="s" /> the {{ formatCount(s) }} most connected
          </label>
        </fieldset>
        <GraphExport :repo="repoRef" :git-ref="gitRef" />
      </div>

      <p v-if="layout.data.analytics_pending || !layout.data.nodes.length" class="box box-empty" role="status">
        <Icon name="clock" /> The graph is drawn once its analytics have laid it out. Its other pages work already.
      </p>
      <section v-else class="box" aria-labelledby="map-h">
        <header class="box-header">
          <h2 id="map-h" class="h">The whole graph</h2>
          <span class="muted small">
            {{ formatCount(layout.data.nodes.length) }} of {{ formatCount(layout.data.total) }} nodes, {{ formatCount(layout.data.edges.length) }} edges
            <template v-if="layout.data.truncated && layout.data.nodes.length >= layout.data.total"> · some edges are left out</template>
          </span>
        </header>
        <ul class="legend small" aria-label="Colours">
          <li v-for="l in legend" :key="l.id">
            <span class="swatch" :class="`slot-${l.slot + 1}`" aria-hidden="true" />{{ l.label }}
          </li>
          <li><span class="swatch other" aria-hidden="true" />Other communities</li>
          <li v-if="picked !== undefined" class="picked">
            Picked out: <span class="strong">{{ communityLabel(picked) }}</span>
            <button type="button" class="btn-link" @click="picked = undefined">Show all</button>
          </li>
        </ul>
        <GraphCanvas :layout="layout.data" :slots="slots" :highlight="picked" :community-label="communityLabel" @open="open" />
      </section>

      <section class="box" aria-labelledby="map-communities-h">
        <header class="box-header">
          <h2 id="map-communities-h" class="h">Communities and their links</h2>
          <span v-if="links.data" class="counter">{{ formatCount(links.data.total) }}</span>
        </header>
        <ErrorState v-if="links.error" :error="links.error" />
        <Loading v-else-if="!links.data" />
        <p v-else-if="!rows.length" class="box-empty">{{ links.data.analytics_pending ? "Communities are found once the graph's analytics have run." : "No communities found." }}</p>
        <div v-else class="table-wrap">
          <table class="table small">
            <thead>
              <tr>
                <th scope="col">Community</th>
                <th scope="col" class="num">Nodes</th>
                <th scope="col" class="num">Files</th>
                <th scope="col">Linked most to (edges, both ways)</th>
                <th scope="col"><span class="sr-only">Pick out</span></th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="r in rows" :key="r.c.id" :class="{ on: picked === r.c.id }">
                <th scope="row">
                  <span class="swatch" :class="r.slot === undefined ? 'other' : `slot-${r.slot + 1}`" aria-hidden="true" />
                  <RouterLink :to="graphCommunityLink(repoRef, r.c.id, gitRef)">{{ r.c.label }}</RouterLink>
                  <div class="muted mono">{{ r.c.directory || "/" }}</div>
                </th>
                <td class="num">{{ formatCount(r.c.size) }}</td>
                <td class="num">{{ formatCount(r.c.files) }}</td>
                <td>
                  <span v-if="!r.out.length" class="muted">None among these</span>
                  <span v-for="(o, i) in r.out" :key="o.id">
                    <template v-if="i">, </template>
                    <RouterLink :to="graphCommunityLink(repoRef, o.id, gitRef)">{{ o.label }}</RouterLink> ({{ formatCount(o.edges) }})
                  </span>
                </td>
                <td>
                  <button v-if="layout.data.nodes.length" type="button" class="btn btn-small" :aria-pressed="picked === r.c.id" @click="pick(r.c.id)">
                    {{ picked === r.c.id ? "Show all" : "Pick out" }}
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
}

.sizes {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-3);
  margin: 0;
  padding: 0;
  border: 0;
}

.sizes legend {
  float: left;
  margin-right: var(--space-1);
}

.legend {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1) var(--space-4);
  margin: 0;
  padding: var(--space-2) var(--space-3);
  list-style: none;
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.legend li {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
}

.picked {
  margin-left: auto;
}

/* The map's palette (GraphCanvas.vue), for the swatches. */
.swatch {
  display: inline-block;
  flex: none;
  width: 10px;
  height: 10px;
  margin-right: var(--space-1);
  border-radius: 50%;
  vertical-align: baseline;
}

.slot-1 {
  background: #257de0;
}
.slot-2 {
  background: #f47230;
}
.slot-3 {
  background: #00b894;
}
.other {
  background: #a1a1aa;
}

:root[data-theme="dark"] .slot-1 {
  background: #338ced;
}
:root[data-theme="dark"] .slot-2 {
  background: #e76624;
}
:root[data-theme="dark"] .slot-3 {
  background: #00a888;
}
:root[data-theme="dark"] .other {
  background: #5c6773;
}

@media (prefers-color-scheme: dark) {
  :root[data-theme="auto"] .slot-1 {
    background: #338ced;
  }
  :root[data-theme="auto"] .slot-2 {
    background: #e76624;
  }
  :root[data-theme="auto"] .slot-3 {
    background: #00a888;
  }
  :root[data-theme="auto"] .other {
    background: #5c6773;
  }
}

.table-wrap {
  overflow-x: auto;
}

.table {
  width: 100%;
  border-collapse: collapse;
}

.table th,
.table td {
  padding: var(--space-2) var(--space-3);
  border-top: var(--border-width) solid var(--color-border-default);
  text-align: left;
  vertical-align: top;
  font-weight: normal;
}

.table thead th {
  border-top: 0;
  color: var(--color-text-muted);
}

.table .num {
  text-align: right;
  font-variant-numeric: tabular-nums;
}

/* Links in the text colour: the app's orange link colour would read as
   the second community's. */
.table a {
  color: var(--color-text-default);
  text-decoration: underline;
  text-decoration-color: var(--color-border-default);
}

.table a:hover {
  text-decoration-color: currentColor;
}

.table tr.on {
  background: var(--color-accent-bg);
}

.btn-link {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link, inherit);
  cursor: pointer;
  text-decoration: underline;
}
</style>
