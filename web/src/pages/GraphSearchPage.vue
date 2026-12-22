<script setup lang="ts">
// Finding nodes of a branch's graph by name (findGraphNodes), narrowed by
// kind and by path. What was asked is in the query, so a search links.
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import NodeList from "@/components/graph/NodeList.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { formatCount, isNoGraph, kindLabel, SEARCH_KINDS } from "@/lib/graph";
import { queryList, queryParam, useGraphRef } from "@/lib/graphref";
import { graphSearchLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const LIMIT = 50;

const router = useRouter();
const { route, repoRef, repo, gitRef } = useGraphRef();
const q = computed(() => queryParam(route.query.q));
const kinds = computed(() => queryList(route.query.kind));
const path = computed(() => queryParam(route.query.path));

// The form's fields, reset from the query when it changes.
const qField = ref("");
const pathField = ref("");
watch([q, path], () => ((qField.value = q.value), (pathField.value = path.value)), { immediate: true });

const go = (over: { q?: string; kind?: string[]; path?: string }) =>
  void router.push(graphSearchLink(repoRef.value, gitRef.value, { q: over.q ?? q.value, kind: over.kind ?? kinds.value, path: over.path ?? path.value }));
const submit = () => go({ q: qField.value.trim(), path: pathField.value.trim() });
const toggleKind = (k: string) => go({ kind: kinds.value.includes(k) ? kinds.value.filter((x) => x !== k) : [...kinds.value, k] });

const results = useLoad(
  () => [repoRef.value, gitRef.value, q.value, kinds.value.join(","), path.value],
  () =>
    q.value
      ? call(
          api.GET("/repos/{owner}/{repo}/graph/nodes", {
            params: {
              path: repoRef.value,
              query: { ref: gitRef.value, q: q.value, limit: LIMIT, ...(kinds.value.length ? { kind: kinds.value } : {}), ...(path.value ? { path_prefix: path.value } : {}) },
            },
          }),
        )
      : Promise.resolve(undefined),
);
</script>

<template>
  <div class="container page stack">
    <GraphNav :repo="repoRef" :git-ref="gitRef" :default-branch="repo.data?.default_branch" page="search" />
    <form class="box search" role="search" @submit.prevent="submit">
      <div class="fields">
        <label class="field grow">
          <span class="small strong">Name</span>
          <input v-model="qField" class="input" type="search" placeholder="A name, qualified name or key fragment" required maxlength="200" />
        </label>
        <label class="field">
          <span class="small strong">Under path</span>
          <input v-model="pathField" class="input mono" type="text" placeholder="internal/server/" maxlength="1000" />
        </label>
        <button type="submit" class="btn btn-primary">Search</button>
      </div>
      <div class="kinds" role="group" aria-label="Kinds">
        <span class="small muted">Kinds</span>
        <button
          v-for="k in SEARCH_KINDS"
          :key="k"
          type="button"
          class="btn btn-small chip"
          :aria-pressed="kinds.includes(k)"
          @click="toggleKind(k)"
        >
          {{ kindLabel(k) }}
        </button>
        <button v-if="kinds.length" type="button" class="link-button small" @click="go({ kind: [] })">Any kind</button>
      </div>
    </form>

    <GraphEmpty v-if="isNoGraph(results.error)" :branch="gitRef" />
    <ErrorState v-else-if="results.error" :error="results.error" />
    <Loading v-else-if="results.loading && !results.data" />
    <section v-else-if="results.data" class="box" aria-labelledby="results-h">
      <header class="box-header">
        <h2 id="results-h" class="h">Matches for “{{ q }}”</h2>
        <span class="counter">{{ results.data.nodes.length >= LIMIT ? `${formatCount(LIMIT)}+` : results.data.nodes.length }}</span>
      </header>
      <p v-if="results.data.approximate && results.data.nodes.length" class="box-row approx small" role="note">
        <Icon name="info" />Nothing is named that, so these are close matches: check them before relying on them.
      </p>
      <p v-if="!results.data.nodes.length" class="box-empty">
        Nothing in the graph matches “{{ q }}”<template v-if="kinds.length || path"> with these filters</template>.
      </p>
      <NodeList v-else v-slot="{ node }" :repo="repoRef" :git-ref="gitRef" :nodes="results.data.nodes">
        <span v-if="node.similarity !== undefined" class="muted small">{{ Math.round(node.similarity * 100) }}% alike</span>
        <span v-if="node.degree" class="muted small" :title="`${node.degree} edges`">{{ formatCount(node.degree) }} edges</span>
      </NodeList>
    </section>
    <p v-else class="muted small hint">
      Search the {{ gitRef }} graph's declarations, files, routes and tables by name. Then open one for what it uses, what uses it and its source.
    </p>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.search {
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

.field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.grow {
  flex: 1 1 280px;
}

.strong {
  font-weight: var(--font-weight-semibold);
}

.kinds {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.chip[aria-pressed="true"] {
  background: var(--color-accent-bg);
  border-color: var(--color-accent-border);
  color: var(--color-text-on-accent);
}

.approx {
  margin: 0;
  display: flex;
  align-items: center;
  gap: var(--space-2);
  color: var(--color-attention-text);
}

.link-button {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  cursor: pointer;
}

.hint {
  margin: 0;
}
</style>
