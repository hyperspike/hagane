<script setup lang="ts">
// How one part of the code reaches another (findGraphPath): the shortest
// chain of edges between two nodes, along every edge or only one way.
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import NodePicker from "@/components/graph/NodePicker.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { edgeLabel, isNoGraph, kindLabel, pathSentence } from "@/lib/graph";
import { queryParam, useGraphRef } from "@/lib/graphref";
import { blobLink, graphNodeLink, graphPathLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { plural } from "@/lib/format";

const router = useRouter();
const { route, repoRef, repo, gitRef } = useGraphRef();
const from = computed(() => queryParam(route.query.from));
const to = computed(() => queryParam(route.query.to));
const directed = computed(() => queryParam(route.query.directed) === "true");

const fromField = ref("");
const toField = ref("");
const directedField = ref(false);
watch([from, to, directed], () => ((fromField.value = from.value), (toField.value = to.value), (directedField.value = directed.value)), { immediate: true });

const submit = () =>
  void router.push(graphPathLink(repoRef.value, gitRef.value, { from: fromField.value.trim(), to: toField.value.trim(), directed: directedField.value ? "true" : undefined }));
const swap = () => ([fromField.value, toField.value] = [toField.value, fromField.value]);

const path = useLoad(
  () => [repoRef.value, gitRef.value, from.value, to.value, directed.value],
  () =>
    from.value && to.value
      ? call(api.GET("/repos/{owner}/{repo}/graph/path", { params: { path: repoRef.value, query: { ref: gitRef.value, from: from.value, to: to.value, directed: directed.value } } }))
      : Promise.resolve(undefined),
);
const steps = computed(() => path.data?.steps ?? []);
const ends = computed(() => [steps.value[0]?.node.name ?? from.value, steps.value.at(-1)?.node.name ?? to.value] as const);
const meetName = computed(() => steps.value.find((s) => s.node.key === path.data?.meet)?.node.name);
</script>

<template>
  <div class="container page stack">
    <GraphNav :repo="repoRef" :git-ref="gitRef" :default-branch="repo.data?.default_branch" page="path" />
    <form class="box ask" @submit.prevent="submit">
      <div class="fields">
        <NodePicker v-model="fromField" class="grow" :repo="repoRef" :git-ref="gitRef" label="From" placeholder="A name or key" />
        <button type="button" class="btn swap" aria-label="Swap the ends" title="Swap" @click="swap"><Icon name="arrow-switch" /></button>
        <NodePicker v-model="toField" class="grow" :repo="repoRef" :git-ref="gitRef" label="To" placeholder="A name or key" />
        <button type="submit" class="btn btn-primary">Find the path</button>
      </div>
      <label class="small ctl"><input v-model="directedField" type="checkbox" /> Only paths whose edges all run one way</label>
    </form>

    <GraphEmpty v-if="isNoGraph(path.error)" :branch="gitRef" />
    <ErrorState v-else-if="path.error" :error="path.error" />
    <Loading v-else-if="path.loading && !path.data" />
    <section v-else-if="path.data" class="box" aria-labelledby="path-h">
      <header class="box-header">
        <h2 id="path-h" class="h">{{ path.data.found ? `${plural(steps.length - 1, "hop")} from ${ends[0]} to ${ends[1]}` : "No path" }}</h2>
      </header>
      <p v-if="!path.data.found" class="box-empty">
        <template v-if="path.data.limited">The search stopped before it could tell: they are more than 12 hops apart, or the search took too long.</template>
        <template v-else-if="directed">Nothing links them with edges all running one way. Try without that.</template>
        <template v-else>Nothing in the graph links them.</template>
      </p>
      <template v-else>
        <p class="box-row small sentence">{{ pathSentence(path.data.direction, ends[0], ends[1], meetName) }}</p>
        <ol class="steps">
          <li v-for="(s, i) in steps" :key="`${i}:${s.node.key}`" class="step" :class="{ meet: s.node.key === path.data.meet }">
            <div v-if="i > 0" class="via muted small">
              <Icon name="arrow-right" :size="12" :class="s.reverse ? 'up' : 'down'" />
              {{ s.via ? edgeLabel(s.reverse ? "in" : "out", s.via) : "" }}
            </div>
            <div class="box-row node">
              <span class="tag tag-outline kind">{{ kindLabel(s.node.kind) }}</span>
              <div class="what">
                <RouterLink :to="graphNodeLink(repoRef, s.node.key, gitRef)" class="name ellipsis">{{ s.node.name }}</RouterLink>
                <RouterLink :to="blobLink(repoRef, gitRef, s.node.file, s.node.start_line)" class="muted small mono ellipsis">
                  {{ s.node.file }}<template v-if="s.node.start_line">:{{ s.node.start_line }}</template>
                </RouterLink>
              </div>
              <span v-if="s.node.key === path.data.meet" class="tag">where it turns</span>
            </div>
          </li>
        </ol>
      </template>
      <p v-if="path.data.stale" class="box-row muted small">The graph changed in the last few minutes: a path through that code may be missed.</p>
    </section>
    <p v-else class="muted small hint">
      Pick two declarations, files or routes to see the shortest chain of calls, references and imports between them: how a handler reaches the database, or why
      two packages are coupled.
    </p>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.ask {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-3);
}

.fields {
  display: flex;
  flex-wrap: wrap;
  align-items: end;
  gap: var(--space-3);
}

.grow {
  flex: 1 1 260px;
}

.swap {
  flex: none;
}

.ctl {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.sentence {
  margin: 0;
}

.steps {
  list-style: none;
  margin: 0;
  padding: var(--space-2) 0;
}

.via {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 2px 0 2px 46px;
}

.via .down {
  transform: rotate(90deg);
}

.via .up {
  transform: rotate(-90deg);
}

.node {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  border-top: 0;
  min-width: 0;
}

.meet .node {
  box-shadow: inset 2px 0 0 var(--color-accent-bg);
}

.kind {
  flex: none;
  min-width: 72px;
  justify-content: center;
}

.what {
  display: flex;
  flex-direction: column;
  min-width: 0;
  flex: 1;
}

.name {
  font-weight: var(--font-weight-medium);
}

.hint {
  margin: 0;
}
</style>
