<script setup lang="ts">
// The repo's Graph tab: a branch's code graph report (getGraphReport),
// with its size, hubs, communities, surprising connections and import
// cycles. A branch with no graph yet gets an empty state, not an error.
import { computed, ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import GraphCommunities from "@/components/graph/GraphCommunities.vue";
import GraphCycles from "@/components/graph/GraphCycles.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphSBOM from "@/components/graph/GraphSBOM.vue";
import GraphHubs from "@/components/graph/GraphHubs.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import GraphSummary from "@/components/graph/GraphSummary.vue";
import GraphSurprises from "@/components/graph/GraphSurprises.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { isNoGraph, reportState } from "@/lib/graph";
import { useGraphRef } from "@/lib/graphref";
import { graphListLink, graphSearchLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const router = useRouter();
const { repoRef, repo, gitRef } = useGraphRef();
const q = ref("");
const search = () => {
  if (q.value.trim()) void router.push(graphSearchLink(repoRef.value, gitRef.value, { q: q.value.trim() }));
};
const report = useLoad(
  () => [repoRef.value, gitRef.value],
  () => call(api.GET("/repos/{owner}/{repo}/graph/report", { params: { path: repoRef.value, query: { ref: gitRef.value } } })),
);
const noGraph = computed(() => isNoGraph(report.error));
const state = computed(() => (report.data ? reportState(report.data) : "ready"));
</script>

<template>
  <div class="container page stack">
    <GraphNav :repo="repoRef" :git-ref="gitRef" :default-branch="repo.data?.default_branch" page="overview" />
    <form v-if="!noGraph" class="find" role="search" @submit.prevent="search">
      <Icon name="search" class="find-icon muted" />
      <input v-model="q" class="input find-input" type="search" placeholder="Find a function, type, file or route by name" aria-label="Find in the graph" />
    </form>

    <GraphEmpty v-if="noGraph" :branch="gitRef" />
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
        <GraphHubs :repo="repoRef" :git-ref="gitRef" :hubs="report.data.hubs" :communities="report.data.communities" :pending="state === 'pending'" :more="report.data.hubs.length >= 10 ? graphListLink(repoRef, 'hubs', gitRef) : undefined" />
        <GraphCommunities
          :repo="repoRef"
          :git-ref="gitRef"
          :communities="report.data.communities"
          :pending="state === 'pending'"
          :more="report.data.communities.length >= 10 ? graphListLink(repoRef, 'communities', gitRef) : undefined"
        />
      </div>
      <GraphSurprises v-if="report.data.surprises.length" :repo="repoRef" :git-ref="gitRef" :surprises="report.data.surprises" />
      <GraphCycles v-if="report.data.cycles.length" :repo="repoRef" :git-ref="gitRef" :cycles="report.data.cycles" :total="report.data.import_cycles" :more="report.data.import_cycles > report.data.cycles.length ? graphListLink(repoRef, 'cycles', gitRef) : undefined" />
      <GraphSBOM :repo="repoRef" :git-ref="gitRef" :vex="!!repo.data?.viewer_permissions?.includes('repo.findings.read')" />
    </template>
  </div>
</template>

<style scoped>
.find {
  position: relative;
  display: flex;
}

.find-icon {
  position: absolute;
  left: 10px;
  top: 50%;
  transform: translateY(-50%);
}

.find-input {
  width: 100%;
  padding-left: 32px;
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
