<script setup lang="ts">
// A symbol page (getGraphNode): a node of a branch's code graph, and in
// views on it, its neighbours grouped by edge kind (filtered by
// listGraphNeighbors), its source, what depends on it, and a diagram of
// the code around it. Keys belong to one branch's graph, so the page
// stays on its branch.
import { computed, ref, watch } from "vue";
import { api } from "@/api/client";
import type { GraphNeighbor } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import FindingList from "@/components/graph/FindingList.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import NeighborGroup from "@/components/graph/NeighborGroup.vue";
import NodeDependents from "@/components/graph/NodeDependents.vue";
import NodeDiagram from "@/components/graph/NodeDiagram.vue";
import NodeHeader from "@/components/graph/NodeHeader.vue";
import NodeSource from "@/components/graph/NodeSource.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { groupNeighbors, isNoGraph, kindLabel } from "@/lib/graph";
import { queryParam, useGraphRef } from "@/lib/graphref";
import { graphFindingsLink, graphLink, graphNodeLink, graphPathLink, param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const MORE = 200;
const VIEWS = [
  { id: "", label: "Neighbours", icon: "graph" },
  { id: "source", label: "Source", icon: "code" },
  { id: "dependents", label: "Dependents", icon: "package-dependents" },
  { id: "diagram", label: "Diagram", icon: "workflow" },
] as const;
type View = (typeof VIEWS)[number]["id"];

const { route, repoRef, repo, gitRef } = useGraphRef();
const key = computed(() => param(route.params.key));
const view = computed<View>(() => {
  const v = queryParam(route.query.view);
  return VIEWS.some((x) => x.id === v) ? (v as View) : "";
});
const limit = ref<number>();
// The neighbour filters: an edge kind and a direction narrow the list to
// listGraphNeighbors, which reads up to MORE of them.
const edgeKind = ref("");
const direction = ref<"any" | "in" | "out">("any");
watch(key, () => ((limit.value = undefined), (edgeKind.value = ""), (direction.value = "any")));

const detail = useLoad(
  () => [repoRef.value, key.value, gitRef.value, limit.value],
  () =>
    call(
      api.GET("/repos/{owner}/{repo}/graph/nodes/{key}", {
        params: { path: { ...repoRef.value, key: key.value }, query: { ref: gitRef.value, ...(limit.value ? { limit: limit.value } : {}) } },
      }),
    ),
);
const filtered = computed(() => !!edgeKind.value || direction.value !== "any");
const narrowed = useLoad(
  () => [repoRef.value, key.value, gitRef.value, edgeKind.value, direction.value],
  () =>
    filtered.value
      ? call(
          api.GET("/repos/{owner}/{repo}/graph/nodes/{key}/neighbors", {
            params: {
              path: { ...repoRef.value, key: key.value },
              query: { ref: gitRef.value, direction: direction.value, limit: MORE, ...(edgeKind.value ? { edge_kind: [edgeKind.value] } : {}) },
            },
          }),
        )
      : Promise.resolve(undefined),
);
// The edge kinds to filter by: those the node's first neighbours have.
const kinds = computed(() => [...new Set((detail.data?.neighbors ?? []).map((n) => n.edge_kind))].sort());
const neighbors = computed(() => (filtered.value ? narrowed.data?.neighbors : detail.data?.neighbors) ?? []);
const groups = computed(() => groupNeighbors<GraphNeighbor>(neighbors.value));
const more = computed(() => !filtered.value && !!detail.data && (detail.data.more_incoming || detail.data.more_outgoing) && limit.value !== MORE);
// CI's findings inside the node, for those who may read findings.
const canFindings = computed(() => !!repo.data?.viewer_permissions?.includes("repo.findings.read"));
const findings = useLoad(
  () => [repoRef.value, key.value, gitRef.value, canFindings.value],
  () =>
    canFindings.value
      ? call(api.GET("/repos/{owner}/{repo}/graph/findings", { params: { path: repoRef.value, query: { ref: gitRef.value, node: key.value, limit: 20 } } })).catch(
          () => undefined,
        )
      : Promise.resolve(undefined),
);
const findingCount = computed(() => findings.data?.findings.length ?? 0);
const viewLink = (v: View) => graphNodeLink(repoRef.value, key.value, gitRef.value, v);
const pathFrom = computed(() => graphPathLink(repoRef.value, gitRef.value, { from: key.value }));
</script>

<template>
  <div class="container page stack">
    <GraphNav :repo="repoRef" :git-ref="gitRef" :default-branch="repo.data?.default_branch" page="node" :to="(r) => graphLink(repoRef, r)" />

    <GraphEmpty v-if="isNoGraph(detail.error)" :branch="gitRef" />
    <ErrorState v-else-if="detail.error" :error="detail.error" />
    <Loading v-else-if="detail.loading && !detail.data" />
    <template v-else-if="detail.data">
      <NodeHeader :repo="repoRef" :git-ref="gitRef" :detail="detail.data" />
      <section v-if="findings.data?.findings.length" class="box" aria-labelledby="node-findings-h">
        <header class="box-header">
          <Icon name="shield" class="attention" />
          <h2 id="node-findings-h" class="h">{{ findingCount === 1 ? "A finding" : `${findingCount === 20 ? "20+" : findingCount} findings` }} in {{ detail.data.node.name }}</h2>
          <span class="spacer" />
          <RouterLink :to="graphFindingsLink(repoRef, gitRef, { path: detail.data.node.file })" class="small">All in {{ detail.data.node.file }}</RouterLink>
        </header>
        <FindingList :repo="repoRef" :git-ref="gitRef" :findings="findings.data.findings" hide-node />
      </section>
      <div class="views">
        <nav class="tabs" aria-label="Symbol views">
          <RouterLink v-for="v in VIEWS" :key="v.id" :to="viewLink(v.id)" class="tab" :aria-current="view === v.id ? 'page' : undefined">
            <Icon :name="v.icon" />{{ v.label }}
          </RouterLink>
        </nav>
        <RouterLink :to="pathFrom" class="btn btn-small path-link hide-mobile"><Icon name="arrow-right" />Path from here</RouterLink>
      </div>

      <template v-if="view === ''">
        <div v-if="kinds.length > 1 || filtered" class="filters">
          <div class="btn-group" role="group" aria-label="Direction">
            <button type="button" class="btn btn-small" :aria-pressed="direction === 'any'" @click="direction = 'any'">Both ways</button>
            <button type="button" class="btn btn-small" :aria-pressed="direction === 'out'" @click="direction = 'out'">It uses</button>
            <button type="button" class="btn btn-small" :aria-pressed="direction === 'in'" @click="direction = 'in'">Uses it</button>
          </div>
          <label class="small ctl">
            <span class="muted">Edges</span>
            <select v-model="edgeKind" class="input input-small" aria-label="Edge kind">
              <option value="">every kind</option>
              <option v-for="k in kinds" :key="k" :value="k">{{ kindLabel(k) }}</option>
            </select>
          </label>
          <span v-if="filtered && narrowed.loading" class="muted small">Loading…</span>
        </div>
        <ErrorState v-if="filtered && narrowed.error" :error="narrowed.error" />
        <p v-else-if="!groups.length && !(filtered && narrowed.loading)" class="box box-empty">
          <template v-if="filtered">No edges of that kind {{ direction === "out" ? "leave" : direction === "in" ? "reach" : "touch" }} {{ detail.data.node.name }}.</template>
          <template v-else>Nothing in the graph links to or from {{ detail.data.node.name }}.</template>
        </p>
        <div v-else class="groups">
          <NeighborGroup v-for="g in groups" :key="g.id" :repo="repoRef" :git-ref="gitRef" :group="g" :node-file="detail.data.node.file" />
        </div>
        <p v-if="more" class="more small">
          <span class="muted">Only the first edges each way are shown.</span>
          <button type="button" class="btn btn-small" :disabled="detail.loading" @click="limit = MORE">Show up to {{ MORE }}</button>
        </p>
      </template>
      <NodeSource v-else-if="view === 'source'" :repo="repoRef" :git-ref="gitRef" :node="detail.data.node" />
      <NodeDependents v-else-if="view === 'dependents'" :repo="repoRef" :git-ref="gitRef" :node="detail.data.node" />
      <NodeDiagram v-else-if="view === 'diagram'" :repo="repoRef" :git-ref="gitRef" :node="detail.data.node" />
    </template>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.attention {
  color: var(--color-attention-text);
}

.views {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.tabs {
  display: flex;
  gap: var(--space-1);
  overflow-x: auto;
  flex: 1;
  min-width: 0;
}

.tab {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex: none;
  padding: 8px 12px;
  margin-bottom: -1px;
  border-bottom: var(--border-tab-active) solid transparent;
  color: var(--color-text-default);
  white-space: nowrap;
}

.tab:hover {
  text-decoration: none;
  border-bottom-color: var(--color-border-default);
}

.tab[aria-current="page"] {
  font-weight: var(--font-weight-semibold);
  border-bottom-color: var(--color-accent-bg);
}

.path-link {
  flex: none;
}

.filters {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-3);
}

.ctl {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 6px;
}

.btn[aria-pressed="true"] {
  background: var(--color-surface-box-header);
  font-weight: var(--font-weight-semibold);
}

.groups {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(min(100%, 420px), 1fr));
  gap: var(--space-4);
  align-items: start;
}

.more {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  margin: 0;
}
</style>
