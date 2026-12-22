<script setup lang="ts">
// A community of a branch's graph (getGraphCommunity): code densely
// connected within and sparsely without, its most connected members, and
// the communities it is most linked to.
import { computed, ref, watch } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import NodeList from "@/components/graph/NodeList.vue";
import Loading from "@/components/Loading.vue";
import { formatCount, isNoGraph, share } from "@/lib/graph";
import { plural } from "@/lib/format";
import { useGraphRef } from "@/lib/graphref";
import { graphCommunityLink, graphLink, param, treeLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const MORE = 200;

const { route, repoRef, repo, gitRef } = useGraphRef();
const id = computed(() => Number(param(route.params.id)));
const limit = ref(50);
watch(id, () => (limit.value = 50));

const detail = useLoad(
  () => [repoRef.value, gitRef.value, id.value, limit.value],
  () =>
    call(
      api.GET("/repos/{owner}/{repo}/graph/communities/{id}", {
        params: { path: { ...repoRef.value, id: id.value }, query: { ref: gitRef.value, limit: limit.value } },
      }),
    ),
);
const c = computed(() => detail.data?.community);
const most = computed(() => Math.max(0, ...(detail.data?.linked ?? []).map((l) => l.edges)));
</script>

<template>
  <div class="container page stack">
    <GraphNav :repo="repoRef" :git-ref="gitRef" :default-branch="repo.data?.default_branch" page="community" :to="(r) => graphLink(repoRef, r)" />

    <GraphEmpty v-if="isNoGraph(detail.error)" :branch="gitRef" />
    <ErrorState v-else-if="detail.error" :error="detail.error" />
    <Loading v-else-if="detail.loading && !detail.data" />
    <template v-else-if="detail.data && c">
      <section class="box" aria-labelledby="community-h">
        <div class="box-body head">
          <span class="muted small">Community {{ c.id }}</span>
          <h1 id="community-h" class="title">{{ c.label }}</h1>
          <p class="small facts">
            <RouterLink :to="treeLink(repoRef, gitRef, c.directory)" class="mono">{{ c.directory || "/" }}</RouterLink>
            <span class="muted">{{ formatCount(c.size) }} nodes · {{ plural(c.files, "file") }}</span>
          </p>
        </div>
      </section>
      <div class="columns">
        <section class="box" aria-labelledby="members-h">
          <header class="box-header">
            <h2 id="members-h" class="h">Most connected members</h2>
            <span class="counter">{{ detail.data.members.length }}</span>
          </header>
          <p v-if="!detail.data.members.length" class="box-empty">No members.</p>
          <NodeList v-else v-slot="{ node }" :repo="repoRef" :git-ref="gitRef" :nodes="detail.data.members">
            <span class="muted small">{{ formatCount(node.degree) }} edges</span>
          </NodeList>
          <p v-if="detail.data.capped && limit < MORE" class="box-row small more">
            <span class="muted">{{ formatCount(c.size - detail.data.members.length) }} more members.</span>
            <button type="button" class="btn btn-small" :disabled="detail.loading" @click="limit = MORE">Show up to {{ MORE }}</button>
          </p>
        </section>
        <section class="box" aria-labelledby="linked-h">
          <header class="box-header">
            <h2 id="linked-h" class="h">Most linked communities</h2>
          </header>
          <p v-if="!detail.data.linked.length" class="box-empty">No edges leave this community.</p>
          <ul v-else class="list">
            <li v-for="l in detail.data.linked" :key="l.id" class="box-row linked">
              <RouterLink :to="graphCommunityLink(repoRef, l.id, gitRef)" class="ellipsis" :title="l.label">{{ l.label }}</RouterLink>
              <span class="bar" aria-hidden="true"><span class="fill" :style="{ width: `${share(l.edges, most)}%` }" /></span>
              <span class="muted small nowrap">{{ plural(l.edges, "edge") }}</span>
            </li>
          </ul>
        </section>
      </div>
    </template>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.head {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.title {
  margin: 0;
  font-size: var(--font-size-lg);
  font-weight: var(--font-weight-semibold);
  overflow-wrap: anywhere;
}

.facts {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-3);
  margin: 0;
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

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.linked {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 80px auto;
  align-items: center;
  gap: var(--space-3);
}

.bar {
  display: block;
  height: 6px;
  border-radius: 3px;
  background: var(--color-surface-inset);
  overflow: hidden;
}

.fill {
  display: block;
  height: 100%;
  background: var(--color-accent-bg);
}

.more {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  margin: 0;
}
</style>
