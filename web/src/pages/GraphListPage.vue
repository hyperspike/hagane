<script setup lang="ts">
// All of a branch graph's hubs, communities or import cycles, up to the
// API's 200: the overview shows only the first few of each. Hubs can be
// ranked by edge count, and take in files and test or generated code.
import { computed } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import GraphCommunities from "@/components/graph/GraphCommunities.vue";
import GraphCycles from "@/components/graph/GraphCycles.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphHubs from "@/components/graph/GraphHubs.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import Loading from "@/components/Loading.vue";
import { isNoGraph } from "@/lib/graph";
import { useGraphRef } from "@/lib/graphref";
import { graphLink, graphListLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const LIMIT = 200;
type List = "hubs" | "communities" | "cycles";
const TITLE: Record<List, string> = { hubs: "Hubs", communities: "Communities", cycles: "Import cycles" };

const route = useRoute();
const router = useRouter();
const { repoRef, repo, gitRef } = useGraphRef();
const list = computed(() => route.params.list as List);
const flag = (k: string) => route.query[k] === "1";
const byDegree = computed(() => flag("by_degree"));
const files = computed(() => flag("files"));
const plumbing = computed(() => flag("plumbing"));
const setFlag = (k: string, on: boolean) =>
  void router.replace(
    graphListLink(repoRef.value, "hubs", gitRef.value, {
      by_degree: byDegree.value ? "1" : undefined,
      files: files.value ? "1" : undefined,
      plumbing: plumbing.value ? "1" : undefined,
      [k]: on ? "1" : undefined,
    }),
  );

const path = computed(() => repoRef.value);
// Hubs name their community, so they need the communities too.
const communities = useLoad(
  () => [path.value, gitRef.value, list.value],
  () =>
    list.value === "cycles"
      ? Promise.resolve(undefined)
      : call(api.GET("/repos/{owner}/{repo}/graph/communities", { params: { path: path.value, query: { ref: gitRef.value, limit: LIMIT } } })),
);
const hubs = useLoad(
  () => [path.value, gitRef.value, list.value, byDegree.value, files.value, plumbing.value],
  () =>
    list.value !== "hubs"
      ? Promise.resolve(undefined)
      : call(
          api.GET("/repos/{owner}/{repo}/graph/hubs", {
            params: {
              path: path.value,
              query: { ref: gitRef.value, limit: LIMIT, by_degree: byDegree.value, include_files: files.value, include_plumbing: plumbing.value },
            },
          }),
        ),
);
const cycles = useLoad(
  () => [path.value, gitRef.value, list.value],
  () =>
    list.value !== "cycles"
      ? Promise.resolve(undefined)
      : call(api.GET("/repos/{owner}/{repo}/graph/cycles", { params: { path: path.value, query: { ref: gitRef.value, limit: LIMIT } } })),
);
const error = computed(() => hubs.error ?? communities.error ?? cycles.error);
const ready = computed(() =>
  list.value === "hubs" ? !!hubs.data && !!communities.data : list.value === "communities" ? !!communities.data : !!cycles.data,
);
</script>

<template>
  <div class="container page stack">
    <GraphNav :repo="repoRef" :git-ref="gitRef" :default-branch="repo.data?.default_branch" page="overview" :to="(r) => graphListLink(repoRef, list, r)" />
    <div class="head">
      <RouterLink :to="graphLink(repoRef, gitRef)" class="small">Overview</RouterLink>
      <span class="muted small">/</span>
      <h1 class="h">{{ TITLE[list] }}</h1>
    </div>
    <fieldset v-if="list === 'hubs'" class="opts small">
      <legend class="sr-only">Ranking</legend>
      <label class="choice"><input type="checkbox" :checked="byDegree" @change="setFlag('by_degree', ($event.target as HTMLInputElement).checked)" />By edge count</label>
      <label class="choice"><input type="checkbox" :checked="files" @change="setFlag('files', ($event.target as HTMLInputElement).checked)" />Include files</label>
      <label class="choice"><input type="checkbox" :checked="plumbing" @change="setFlag('plumbing', ($event.target as HTMLInputElement).checked)" />Include tests and generated code</label>
    </fieldset>

    <GraphEmpty v-if="isNoGraph(error)" :branch="gitRef" />
    <ErrorState v-else-if="error" :error="error" />
    <Loading v-else-if="!ready" />
    <template v-else>
      <GraphHubs v-if="list === 'hubs'" :repo="repoRef" :git-ref="gitRef" :hubs="hubs.data!.nodes" :communities="communities.data!.communities" :pending="false" />
      <GraphCommunities v-else-if="list === 'communities'" :repo="repoRef" :git-ref="gitRef" :communities="communities.data!.communities" :pending="false" />
      <template v-else>
        <GraphCycles v-if="cycles.data!.cycles.length" :repo="repoRef" :git-ref="gitRef" :cycles="cycles.data!.cycles" :total="cycles.data!.total" />
        <p v-else class="box box-empty">No import cycles: no modules import each other in a loop.</p>
      </template>
      <p v-if="list !== 'cycles' && (list === 'hubs' ? hubs.data!.nodes.length : communities.data!.communities.length) >= LIMIT" class="muted small">
        The first {{ LIMIT }} shown.
      </p>
    </template>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h);
}

.head {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
}

.opts {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-4);
  margin: 0;
  padding: 0;
  border: 0;
}
</style>
