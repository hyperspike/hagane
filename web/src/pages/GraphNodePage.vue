<script setup lang="ts">
// A symbol page (getGraphNode): a node of a branch's code graph, what it
// depends on and what depends on it, grouped by edge kind. Keys belong to
// one branch's graph, so the page stays on its branch.
import { computed, ref, watch } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import type { GraphNeighbor } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import NeighborGroup from "@/components/graph/NeighborGroup.vue";
import NodeHeader from "@/components/graph/NodeHeader.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { groupNeighbors, isNoGraph } from "@/lib/graph";
import { graphLink, param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";

const MORE = 200;

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const key = computed(() => param(route.params.key));
const gitRef = computed(() => param(route.query.ref as string | string[] | undefined) || repo.data!.default_branch);
const limit = ref<number>();
watch(key, () => (limit.value = undefined));

const detail = useLoad(
  () => [repoRef.value, key.value, gitRef.value, limit.value],
  () =>
    call(
      api.GET("/repos/{owner}/{repo}/graph/nodes/{key}", {
        params: { path: { ...repoRef.value, key: key.value }, query: { ref: gitRef.value, ...(limit.value ? { limit: limit.value } : {}) } },
      }),
    ),
);
const groups = computed(() => groupNeighbors<GraphNeighbor>(detail.data?.neighbors ?? []));
const more = computed(() => !!detail.data && (detail.data.more_incoming || detail.data.more_outgoing) && limit.value !== MORE);
</script>

<template>
  <div class="container page stack">
    <nav class="crumbs small" aria-label="Breadcrumb">
      <RouterLink :to="graphLink(repoRef, gitRef)"><Icon name="graph" />Graph</RouterLink>
      <span class="muted">/</span>
      <span class="muted"><Icon name="git-branch" :size="12" /> {{ gitRef }}</span>
      <template v-if="detail.data">
        <span class="muted">/</span>
        <span class="strong ellipsis">{{ detail.data.node.name }}</span>
      </template>
    </nav>

    <GraphEmpty v-if="isNoGraph(detail.error)" :branch="gitRef" />
    <ErrorState v-else-if="detail.error" :error="detail.error" />
    <Loading v-else-if="detail.loading && !detail.data" />
    <template v-else-if="detail.data">
      <NodeHeader :repo="repoRef" :git-ref="gitRef" :detail="detail.data" />
      <p v-if="!groups.length" class="box box-empty">Nothing in the graph links to or from {{ detail.data.node.name }}.</p>
      <div v-else class="groups">
        <NeighborGroup v-for="g in groups" :key="g.id" :repo="repoRef" :git-ref="gitRef" :group="g" :node-file="detail.data.node.file" />
      </div>
      <p v-if="more" class="more small">
        <span class="muted">Only the first edges each way are shown.</span>
        <button type="button" class="btn btn-small" :disabled="detail.loading" @click="limit = MORE">Show up to {{ MORE }}</button>
      </p>
    </template>
  </div>
</template>

<style scoped>
.crumbs {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
}

.crumbs a,
.crumbs span {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.strong {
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
