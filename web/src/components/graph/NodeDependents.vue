<script setup lang="ts">
// Everything that transitively depends on a node (listGraphDependents):
// by file, the riskiest code among it, the tests that reach the node and
// how to run them, and files that change with its own.
import { computed, ref, watch } from "vue";
import { api } from "@/api/client";
import type { GraphNode } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import NodeList from "@/components/graph/NodeList.vue";
import { plural } from "@/lib/format";
import { formatCount, share } from "@/lib/graph";
import { blobLink, graphNodeLink, type RepoRef } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const props = defineProps<{ repo: RepoRef; gitRef: string; node: GraphNode }>();
// Unset: the server's default, 3 hops (6 for a dependency).
const depth = ref<number>();
const limit = ref(100);
watch(() => props.node.key, () => ((depth.value = undefined), (limit.value = 100)));

const deps = useLoad(
  () => [props.repo, props.gitRef, props.node.key, depth.value, limit.value],
  () =>
    call(
      api.GET("/repos/{owner}/{repo}/graph/nodes/{key}/dependents", {
        params: { path: { ...props.repo, key: props.node.key }, query: { ref: props.gitRef, limit: limit.value, ...(depth.value ? { depth: depth.value } : {}) } },
      }),
    ),
);
const d = computed(() => deps.data);
const widest = computed(() => Math.max(0, ...(d.value?.files ?? []).map((f) => f.nodes)));
const view = ref<"files" | "declarations">("files");

const copied = ref("");
async function copy(command: string) {
  await navigator.clipboard.writeText(command);
  copied.value = command;
  setTimeout(() => (copied.value = ""), 2000);
}
</script>

<template>
  <div class="stack">
    <div class="controls">
      <label class="small ctl">
        <span class="muted">Hops back</span>
        <select v-model.number="depth" class="input input-small" aria-label="Hops back along dependency edges">
          <option :value="undefined">default</option>
          <option v-for="n in 6" :key="n" :value="n">{{ n }}</option>
        </select>
      </label>
      <span v-if="d" class="muted small">
        {{ formatCount(d.dependents.length) }}<template v-if="d.capped">+</template> {{ d.dependents.length === 1 ? "declaration depends" : "declarations depend" }} on
        {{ node.name }}, in {{ plural(d.files.length, "file") }}.
      </span>
      <span v-if="d?.stale" class="small attention"><Icon name="clock" :size="12" /> The graph changed in the last few minutes: some may be missing.</span>
    </div>
    <ErrorState v-if="deps.error" :error="deps.error" />
    <Loading v-else-if="deps.loading && !d" />
    <template v-else-if="d">
      <section v-if="d.hotspots.length" class="box" aria-labelledby="hot-h">
        <header class="box-header">
          <Icon name="zap" class="attention" />
          <h2 id="hot-h" class="h">Review these most closely</h2>
          <span class="muted small hide-mobile">Complex code, in files that change often</span>
        </header>
        <ul class="list">
          <li v-for="h in d.hotspots" :key="h.key" class="box-row row">
            <RouterLink :to="graphNodeLink(repo, h.key, gitRef)" class="strong ellipsis">{{ h.name }}</RouterLink>
            <RouterLink :to="blobLink(repo, gitRef, h.file, h.start_line)" class="muted small mono ellipsis">{{ h.file }}</RouterLink>
            <span class="spacer" />
            <span class="muted small nowrap">complexity {{ h.complexity }} · {{ h.file_commits }}+ commits</span>
          </li>
        </ul>
      </section>

      <div class="columns">
        <section class="box" aria-labelledby="deps-h">
          <header class="box-header">
            <h2 id="deps-h" class="h">Depends on {{ node.name }}</h2>
            <span class="spacer" />
            <div class="btn-group" role="group" aria-label="Group by">
              <button type="button" class="btn btn-small" :aria-pressed="view === 'files'" @click="view = 'files'">Files</button>
              <button type="button" class="btn btn-small" :aria-pressed="view === 'declarations'" @click="view = 'declarations'">Declarations</button>
            </div>
          </header>
          <p v-if="!d.dependents.length" class="box-empty">Nothing depends on {{ node.name }}.</p>
          <ul v-else-if="view === 'files'" class="list">
            <li v-for="f in d.files" :key="f.path" class="box-row dep">
              <RouterLink :to="blobLink(repo, gitRef, f.path)" class="mono small ellipsis">{{ f.path }}</RouterLink>
              <span class="bar" aria-hidden="true"><span class="fill" :style="{ width: `${share(f.nodes, widest)}%` }" /></span>
              <span class="muted small nowrap count">{{ f.nodes }}</span>
            </li>
          </ul>
          <NodeList v-else v-slot="{ node: n }" :repo="repo" :git-ref="gitRef" :nodes="d.dependents">
            <span v-if="n.depth !== undefined" class="muted small nowrap" title="Dependency hops from the node">{{ plural(n.depth, "hop") }}</span>
          </NodeList>
          <p v-if="d.capped && limit < 200" class="box-row small more">
            <span class="muted">The search stopped at {{ limit }}.</span>
            <button type="button" class="btn btn-small" :disabled="deps.loading" @click="limit = 200">Show up to 200</button>
          </p>
        </section>

        <div class="stack">
          <section class="box" aria-labelledby="dtests-h">
            <header class="box-header">
              <Icon name="beaker" class="secondary" />
              <h2 id="dtests-h" class="h">Tests that reach it</h2>
              <span class="counter">{{ d.tests.length }}<template v-if="d.tests_capped">+</template></span>
            </header>
            <p v-if="!d.tests.length" class="box-empty">No test reaches {{ node.name }}.</p>
            <template v-else>
              <div v-for="r in d.test_runs" :key="r.command" class="box-row run">
                <span class="tag">{{ r.framework }}</span>
                <code class="mono small cmd">{{ r.command }}</code>
                <button type="button" class="btn btn-small" :aria-label="`Copy the ${r.framework} command`" @click="copy(r.command)">
                  <Icon name="copy" />{{ copied === r.command ? "Copied" : "Copy" }}
                </button>
              </div>
              <ul class="list">
                <li v-for="t in d.tests" :key="t.key" class="box-row row">
                  <RouterLink :to="graphNodeLink(repo, t.key, gitRef)" class="strong ellipsis">{{ t.name }}</RouterLink>
                  <span class="spacer" />
                  <span v-if="t.depth !== undefined" class="muted small nowrap">{{ plural(t.depth, "hop") }}</span>
                </li>
              </ul>
            </template>
          </section>

          <section v-if="d.changes_with.length" class="box" aria-labelledby="dcw-h">
            <header class="box-header">
              <h2 id="dcw-h" class="h">Usually changes with</h2>
            </header>
            <ul class="list">
              <li v-for="c in d.changes_with" :key="c.partner" class="box-row row">
                <RouterLink :to="blobLink(repo, gitRef, c.partner)" class="mono small ellipsis">{{ c.partner }}</RouterLink>
                <span class="spacer" />
                <span class="muted small nowrap" title="The share of the rarer file's commits that touched both">{{ c.confidence }}%</span>
              </li>
            </ul>
          </section>
        </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.controls {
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

.attention {
  color: var(--color-attention-text);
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

.row {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  min-width: 0;
}

.strong {
  font-weight: var(--font-weight-medium);
}

.dep {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 80px 3ch;
  align-items: center;
  gap: var(--space-3);
}

.count {
  text-align: right;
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

.run {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.cmd {
  flex: 1;
  min-width: 0;
  overflow-wrap: anywhere;
}

.more {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  margin: 0;
}

.btn[aria-pressed="true"] {
  background: var(--color-surface-box-header);
  font-weight: var(--font-weight-semibold);
}
</style>
