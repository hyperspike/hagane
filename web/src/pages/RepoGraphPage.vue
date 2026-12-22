<script setup lang="ts">
// The repo's Graph tab: a branch's code graph report (getGraphReport),
// with its size, hubs, communities, surprising connections and import
// cycles. A branch with no graph yet gets an empty state, not an error.
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import GraphCommunities from "@/components/graph/GraphCommunities.vue";
import GraphCycles from "@/components/graph/GraphCycles.vue";
import GraphHubs from "@/components/graph/GraphHubs.vue";
import GraphSummary from "@/components/graph/GraphSummary.vue";
import GraphSurprises from "@/components/graph/GraphSurprises.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RefSelector from "@/components/RefSelector.vue";
import RelTime from "@/components/RelTime.vue";
import { shortSha } from "@/lib/format";
import { isNoGraph, reportState } from "@/lib/graph";
import { commitLink, graphLink, param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const gitRef = computed(() => param(route.query.ref as string | string[] | undefined) || repo.data!.default_branch);
const report = useLoad(
  () => [repoRef.value, gitRef.value],
  () => call(api.GET("/repos/{owner}/{repo}/graph/report", { params: { path: repoRef.value, query: { ref: gitRef.value } } })),
);
const noGraph = computed(() => isNoGraph(report.error));
const state = computed(() => (report.data ? reportState(report.data) : "ready"));
</script>

<template>
  <div class="container page stack">
    <div class="toolbar">
      <RefSelector :repo="repoRef" :current="gitRef" :default-branch="repo.data?.default_branch" :to="(r) => graphLink(repoRef, r)" />
      <span v-if="report.data" class="muted small">
        Graph of <RouterLink :to="commitLink(repoRef, report.data.commit_id)" class="sha">{{ shortSha(report.data.commit_id) }}</RouterLink>, built
        <RelTime :at="report.data.updated_at" />
      </span>
    </div>

    <div v-if="noGraph" class="box box-empty empty" role="status">
      <Icon name="graph" :size="24" />
      <h2>No code graph for {{ gitRef }} yet</h2>
      <p>Hagane builds a branch's graph from what is pushed to it. Once one is built, this page shows its hubs, communities and import cycles.</p>
    </div>
    <ErrorState v-else-if="report.error" :error="report.error" />
    <Loading v-else-if="report.loading && !report.data" />
    <template v-else-if="report.data">
      <p v-if="state !== 'ready'" class="notice small" role="status">
        <Icon :name="state === 'pending' ? 'clock' : 'sync'" />
        <template v-if="state === 'pending'">The latest build's analytics haven't run yet. The counts are current; hubs, communities and surprises fill in once they have.</template>
        <template v-else>The graph's analytics are being refreshed. Hubs and communities may still change.</template>
      </p>
      <GraphSummary :report="report.data" />
      <div class="columns">
        <GraphHubs :repo="repoRef" :git-ref="gitRef" :hubs="report.data.hubs" :communities="report.data.communities" :pending="state === 'pending'" />
        <GraphCommunities :repo="repoRef" :git-ref="gitRef" :communities="report.data.communities" :pending="state === 'pending'" />
      </div>
      <GraphSurprises v-if="report.data.surprises.length" :repo="repoRef" :git-ref="gitRef" :surprises="report.data.surprises" />
      <GraphCycles v-if="report.data.cycles.length" :repo="repoRef" :git-ref="gitRef" :cycles="report.data.cycles" :total="report.data.import_cycles" />
    </template>
  </div>
</template>

<style scoped>
.toolbar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-3);
}

.empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: var(--space-2);
}

.empty h2 {
  color: var(--color-text-strong);
  font-size: var(--font-size-h);
}

.empty p {
  max-width: 52ch;
  margin: 0;
}

.notice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  padding: var(--space-2) var(--space-3);
  border: var(--border-width) solid var(--color-accent-border);
  border-radius: var(--radius-default);
  background: var(--color-accent-bg);
}

.columns {
  display: grid;
  grid-template-columns: minmax(0, 3fr) minmax(0, 2fr);
  gap: var(--space-4);
  align-items: start;
}

@media (max-width: 1012px) {
  .columns {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
