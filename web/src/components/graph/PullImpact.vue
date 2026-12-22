<script setup lang="ts">
// A pull request's Impact tab (getPullImpact): what it changes in the base
// branch's code graph, what depends on that, the tests to run, the
// communities it touches, and files that usually change with it but don't
// here. Node keys are the base graph's, so links go to the base branch.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import type { Pull } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { plural } from "@/lib/format";
import { formatCount, isNoGraph, kindLabel, share } from "@/lib/graph";
import { blobLink, graphCommunityLink, graphNodeLink, type RepoRef } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const props = defineProps<{ repo: RepoRef; pull: Pull }>();

// Reloaded when the head moves: a push changes what the pull request does.
const impact = useLoad(
  () => [props.repo, props.pull.number, props.pull.head.sha],
  () => call(api.GET("/repos/{owner}/{repo}/pulls/{number}/impact", { params: { path: { ...props.repo, number: props.pull.number } } })),
);
const base = computed(() => impact.data?.base_ref ?? props.pull.base.ref);
const widest = computed(() => Math.max(0, ...(impact.data?.dependent_files ?? []).map((f) => f.nodes)));

const copied = ref("");
async function copy(command: string) {
  await navigator.clipboard.writeText(command);
  copied.value = command;
  setTimeout(() => (copied.value = ""), 2000);
}
</script>

<template>
  <GraphEmpty v-if="isNoGraph(impact.error)" :branch="pull.base.ref" />
  <ErrorState v-else-if="impact.error" :error="impact.error" />
  <Loading v-else-if="impact.loading && !impact.data" />
  <div v-else-if="impact.data" class="stack impact">
    <section class="box" aria-labelledby="impact-h">
      <header class="box-header">
        <Icon name="graph" class="secondary" />
        <h2 id="impact-h" class="h">Impact on {{ base }}</h2>
        <span class="spacer" />
        <span class="muted small" :title="impact.data.mode === 'graph' ? 'Only declarations that differ count' : 'Every declaration in a changed file counts'">
          <template v-if="impact.data.mode === 'graph'">Compared with {{ impact.data.head_ref }}'s graph</template>
          <template v-else>Compared by file: the head branch has no graph</template>
        </span>
      </header>
      <div class="box-body">
        <p class="summary">{{ impact.data.summary }}</p>
        <dl class="stats">
          <div>
            <dt class="muted small">Changed</dt>
            <dd>{{ formatCount(impact.data.changed) }} <span class="muted small">in {{ plural(impact.data.files, "file") }}</span></dd>
          </div>
          <div>
            <dt class="muted small">Depend on it</dt>
            <dd>
              {{ formatCount(impact.data.dependents) + (impact.data.capped ? "+" : "") }}
              <span class="muted small">in {{ plural(impact.data.dependent_files.length, "file") }}</span>
            </dd>
          </div>
          <div>
            <dt class="muted small">Tests</dt>
            <dd>{{ formatCount(impact.data.tests.length) }}<template v-if="impact.data.tests_capped">+</template></dd>
          </div>
          <div>
            <dt class="muted small">Communities</dt>
            <dd>{{ impact.data.communities.length }}</dd>
          </div>
        </dl>
        <p v-if="impact.data.unmatched_files" class="muted small note">
          {{ plural(impact.data.unmatched_files, "changed path") }} {{ impact.data.unmatched_files === 1 ? "isn't" : "aren't" }} in the graph: new, deleted or not extracted.
        </p>
      </div>
    </section>

    <section v-if="impact.data.changes_with.length" class="box" aria-labelledby="partners-h">
      <header class="box-header">
        <Icon name="alert" class="attention" />
        <h2 id="partners-h" class="h">Usually changes with</h2>
        <span class="muted small hide-mobile">Files that change with these ones, which this pull request leaves alone</span>
      </header>
      <ul class="list">
        <li v-for="c in impact.data.changes_with" :key="`${c.file}>${c.partner}`" class="box-row">
          <RouterLink :to="blobLink(repo, base, c.partner)" class="mono small ellipsis">{{ c.partner }}</RouterLink>
          <span class="muted small ellipsis">with <span class="mono">{{ c.file }}</span></span>
          <span class="spacer" />
          <span class="muted small nowrap" title="The share of the rarer file's commits that touched both">{{ c.confidence }}% of the time</span>
        </li>
      </ul>
    </section>

    <div class="columns">
      <section class="box" aria-labelledby="changed-h">
        <header class="box-header">
          <h2 id="changed-h" class="h">Changed</h2>
          <span class="counter">{{ impact.data.changed }}</span>
          <span v-if="impact.data.changed > impact.data.changed_top.length" class="muted small">the most connected shown</span>
        </header>
        <p v-if="!impact.data.changed_top.length" class="box-empty">No declarations the graph knows change.</p>
        <ul v-else class="list">
          <li v-for="n in impact.data.changed_top" :key="n.key" class="box-row">
            <span class="tag tag-outline kind">{{ kindLabel(n.kind) }}</span>
            <span class="who">
              <RouterLink :to="graphNodeLink(repo, n.key, base)" class="strong ellipsis">{{ n.name }}</RouterLink>
              <span class="muted small mono ellipsis">{{ n.file }}</span>
            </span>
            <span class="spacer" />
            <span class="muted small nowrap">{{ formatCount(n.degree) }} edges</span>
          </li>
        </ul>
      </section>

      <section class="box" aria-labelledby="dependents-h">
        <header class="box-header">
          <h2 id="dependents-h" class="h">Depends on it</h2>
          <span class="counter">{{ impact.data.dependent_files.length }}</span>
        </header>
        <p v-if="!impact.data.dependent_files.length" class="box-empty">Nothing outside the changed files depends on them.</p>
        <ul v-else class="list">
          <li v-for="f in impact.data.dependent_files" :key="f.path" class="box-row dep">
            <RouterLink :to="blobLink(repo, base, f.path)" class="mono small ellipsis">{{ f.path }}</RouterLink>
            <span class="bar" aria-hidden="true"><span class="fill" :style="{ width: `${share(f.nodes, widest)}%` }" /></span>
            <span class="muted small nowrap count">{{ f.nodes }}</span>
          </li>
        </ul>
      </section>
    </div>

    <section class="box" aria-labelledby="tests-h">
      <header class="box-header">
        <Icon name="checklist" class="secondary" />
        <h2 id="tests-h" class="h">Tests to run</h2>
        <span class="counter">{{ impact.data.tests.length }}</span>
        <span v-if="impact.data.tests_capped" class="muted small">the search stopped early: there may be more</span>
      </header>
      <p v-if="!impact.data.tests.length" class="box-empty">No tests depend on the change.</p>
      <template v-else>
        <div v-for="r in impact.data.test_runs" :key="r.command" class="box-row run">
          <span class="tag">{{ r.framework }}</span>
          <code class="mono small cmd">{{ r.command }}</code>
          <button type="button" class="btn btn-small" :aria-label="`Copy the ${r.framework} command`" @click="copy(r.command)">
            <Icon name="copy" />{{ copied === r.command ? "Copied" : "Copy" }}
          </button>
        </div>
        <ul class="list">
          <li v-for="t in impact.data.tests" :key="t.key" class="box-row">
            <RouterLink :to="graphNodeLink(repo, t.key, base)" class="strong ellipsis">{{ t.name }}</RouterLink>
            <span class="muted small mono ellipsis">{{ t.file }}</span>
            <span class="spacer" />
            <span v-if="t.depth !== undefined" class="muted small nowrap" title="Dependency hops from the change">{{ t.depth === 0 ? "changed" : plural(t.depth, "hop") }}</span>
          </li>
        </ul>
      </template>
    </section>

    <section v-if="impact.data.communities.length" class="box" aria-labelledby="communities-h">
      <header class="box-header">
        <h2 id="communities-h" class="h">Communities touched</h2>
        <span class="counter">{{ impact.data.communities.length }}</span>
      </header>
      <ul class="list">
        <li v-for="c in impact.data.communities" :key="c.id" class="box-row">
          <RouterLink :to="graphCommunityLink(repo, c.id, base)" class="ellipsis">{{ c.label }}</RouterLink>
          <span class="spacer" />
          <span class="muted small nowrap">{{ c.changed }} changed · {{ c.dependents }} depend</span>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.impact {
  margin-top: var(--space-4);
}

.summary {
  margin: 0 0 var(--space-3);
}

.stats {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-6);
  margin: 0;
}

.stats dd {
  margin: 0;
  font-size: var(--font-size-lg);
  font-weight: var(--font-weight-semibold);
  color: var(--color-text-strong);
}

.note {
  margin: var(--space-3) 0 0;
}

.attention {
  color: var(--color-attention-text);
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.columns {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(100%, 420px), 1fr));
  gap: var(--space-4);
  align-items: start;
}

.kind {
  flex: none;
  min-width: 80px;
  justify-content: center;
}

.who {
  display: flex;
  flex-direction: column;
  min-width: 0;
}

.strong {
  font-weight: var(--font-weight-semibold);
}

.nowrap {
  white-space: nowrap;
}

.dep .bar {
  flex: none;
  display: block;
  width: 80px;
  height: 6px;
  margin-left: auto;
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
  overflow: hidden;
}

.dep .fill {
  display: block;
  height: 100%;
  background: var(--color-accent-border);
}

.dep .count {
  width: 2ch;
  text-align: right;
}

.run {
  background: var(--color-surface-inset);
}

.cmd {
  flex: 1;
  min-width: 0;
  overflow-x: auto;
  white-space: nowrap;
}
</style>
