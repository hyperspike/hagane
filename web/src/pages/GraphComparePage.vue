<script setup lang="ts">
// Comparing two branches' code graphs: what the head would do to the base
// (getGraphImpact, as on a pull request's Impact tab), and what its graph
// changes (compareGraphBranches): declarations added, removed or changed,
// dependencies made or dropped, and architecture rules broken or mended.
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import type { GraphEdgeChange, GraphNodeChange } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import ImpactView from "@/components/graph/ImpactView.vue";
import ImportChain from "@/components/graph/ImportChain.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { plural, shortSha } from "@/lib/format";
import { formatCount, isNoGraph, keyName, kindLabel } from "@/lib/graph";
import { queryParam, useGraphBranches, useGraphRef } from "@/lib/graphref";
import { blobLink, commitLink, graphCompareLink, graphNodeLink, graphRulesLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const LIMIT = 100;
const router = useRouter();
const { route, repoRef, repo } = useGraphRef();
const defaultBranch = computed(() => repo.data!.default_branch);
const base = computed(() => queryParam(route.query.base) || defaultBranch.value);
const head = computed(() => queryParam(route.query.head));
const view = computed(() => (queryParam(route.query.view) === "changes" ? "changes" : "impact"));
const branches = useGraphBranches();

const baseField = ref("");
const headField = ref("");
watch([base, head], () => ((baseField.value = base.value), (headField.value = head.value)), { immediate: true });
const go = (q: { base?: string; head?: string; view?: string }) =>
  void router.push(
    graphCompareLink(repoRef.value, "", {
      base: (q.base ?? base.value) === defaultBranch.value ? undefined : (q.base ?? base.value),
      head: q.head ?? head.value,
      view: (q.view ?? view.value) === "impact" ? undefined : (q.view ?? view.value),
    }),
  );
const submit = () => go({ base: baseField.value, head: headField.value });
const swap = () => go({ base: head.value, head: base.value });
const ready = computed(() => !!head.value && head.value !== base.value);

const impact = useLoad(
  () => [repoRef.value, base.value, head.value, view.value],
  () =>
    ready.value && view.value === "impact"
      ? call(api.GET("/repos/{owner}/{repo}/graph/impact", { params: { path: repoRef.value, query: { base: base.value, head: head.value } } }))
      : Promise.resolve(undefined),
);
const diff = useLoad(
  () => [repoRef.value, base.value, head.value],
  () =>
    ready.value
      ? call(api.GET("/repos/{owner}/{repo}/graph/compare", { params: { path: repoRef.value, query: { base: base.value, head: head.value, limit: LIMIT } } }))
      : Promise.resolve(undefined),
);
const d = computed(() => diff.data);
const err = computed(() => (view.value === "impact" ? impact.error : undefined) ?? diff.error);
// The branch with no graph, as the 404 names it.
const missing = computed(() => (isNoGraph(err.value) ? (/branch (\S+) has no/.exec(err.value?.problem?.detail ?? "")?.[1] ?? head.value) : ""));

// A node change links to the graph that has the node: the head's, unless
// the head removed it.
const nodeLink = (c: GraphNodeChange) => graphNodeLink(repoRef.value, c.key, c.change === "removed" ? base.value : head.value);
const edgeRef = (e: GraphEdgeChange) => (e.change === "removed" ? base.value : head.value);
const CHANGE_ICON: Record<string, string> = { added: "+", removed: "−", changed: "~" };
const rulesNews = computed(() => (d.value?.rules ? d.value.rules.introduced.length + d.value.rules.fixed.length : 0));
</script>

<template>
  <div class="container page stack">
    <GraphNav
      :repo="repoRef"
      :git-ref="head || base"
      :default-branch="defaultBranch"
      page="compare"
      :to="(r) => graphCompareLink(repoRef, '', { base: base === defaultBranch ? undefined : base, head: r })"
    />
    <form class="box pick" @submit.prevent="submit">
      <label class="field">
        <span class="small strong">Base</span>
        <select v-model="baseField" class="input">
          <option v-if="!branches.data?.branches.some((b) => b.ref === baseField)" :value="baseField">{{ baseField }}</option>
          <option v-for="b in branches.data?.branches ?? []" :key="b.ref" :value="b.ref">{{ b.ref }}</option>
        </select>
      </label>
      <button type="button" class="btn swap" aria-label="Swap base and head" title="Swap" :disabled="!head" @click="swap"><Icon name="arrow-left" /></button>
      <label class="field">
        <span class="small strong">Head</span>
        <select v-model="headField" class="input" required>
          <option value="" disabled>Pick a branch</option>
          <option v-if="headField && !branches.data?.branches.some((b) => b.ref === headField)" :value="headField">{{ headField }}</option>
          <option v-for="b in branches.data?.branches ?? []" :key="b.ref" :value="b.ref" :disabled="b.ref === baseField">{{ b.ref }}</option>
        </select>
      </label>
      <button type="submit" class="btn btn-primary">Compare</button>
      <span class="muted small">Only branches with code graphs are listed.</span>
    </form>

    <p v-if="!head" class="muted small hint">Pick a branch to see what it would do to {{ base }}: what it changes, what depends on that, and the tests to run.</p>
    <p v-else-if="head === base" class="muted small hint">Pick two different branches.</p>
    <GraphEmpty v-else-if="missing" :branch="missing" />
    <ErrorState v-else-if="err" :error="err" />
    <template v-else>
      <section v-if="d" class="box" aria-labelledby="cmp-h">
        <header class="box-header wrap">
          <Icon name="git-compare" class="secondary" />
          <h2 id="cmp-h" class="h">{{ d.head_ref }} against {{ d.base_ref }}</h2>
          <span class="spacer" />
          <span class="muted small">
            <RouterLink :to="commitLink(repoRef, d.base_commit_id)" class="sha">{{ shortSha(d.base_commit_id) }}</RouterLink>
            …
            <RouterLink :to="commitLink(repoRef, d.head_commit_id)" class="sha">{{ shortSha(d.head_commit_id) }}</RouterLink>
          </span>
        </header>
        <div class="box-body">
          <dl class="stats">
            <div>
              <dt class="muted small">Declarations</dt>
              <dd>
                <span class="add">+{{ formatCount(d.nodes.added) }}</span> <span class="del">−{{ formatCount(d.nodes.removed) }}</span>
                <span class="chg">~{{ formatCount(d.nodes.changed) }}</span>
              </dd>
            </div>
            <div>
              <dt class="muted small">Edges</dt>
              <dd><span class="add">+{{ formatCount(d.edges.added) }}</span> <span class="del">−{{ formatCount(d.edges.removed) }}</span></dd>
            </div>
            <div>
              <dt class="muted small" title="Edges between code on both branches: dependencies made or dropped">Rewired</dt>
              <dd><span class="add">+{{ formatCount(d.edges.rewired_added) }}</span> <span class="del">−{{ formatCount(d.edges.rewired_removed) }}</span></dd>
            </div>
            <div>
              <dt class="muted small">Files</dt>
              <dd>{{ formatCount(d.files.length) }}</dd>
            </div>
            <div v-if="d.rules">
              <dt class="muted small">Rule violations</dt>
              <dd>
                <span :class="{ del: d.rules.introduced.length }">+{{ d.rules.introduced.length }}</span>
                <span :class="{ add: d.rules.fixed.length }">−{{ d.rules.fixed.length }}</span>
              </dd>
            </div>
          </dl>
          <p v-if="d.warning" class="note small attention"><Icon name="alert" :size="12" /> {{ d.warning }}</p>
        </div>
      </section>

      <section v-if="d?.rules && rulesNews" class="box" aria-labelledby="cmp-rules-h">
        <header class="box-header">
          <Icon name="law" :class="d.rules.introduced.length ? 'attention' : 'secondary'" />
          <h2 id="cmp-rules-h" class="h">Architecture rules</h2>
          <span class="spacer" />
          <RouterLink :to="graphRulesLink(repoRef, head, { baseline: base })" class="small">All rules on {{ head }}</RouterLink>
        </header>
        <ul class="list">
          <li v-for="v in d.rules.introduced" :key="`i:${v.key}`" class="box-row violation">
            <div class="vhead">
              <span class="tag broken">breaks</span>
              <code class="mono small">{{ v.rule }}</code>
            </div>
            <p v-if="v.why" class="muted small why">{{ v.why }}</p>
            <ImportChain v-if="v.path.length" :repo="repoRef" :git-ref="head" :hops="v.path" />
          </li>
          <li v-for="v in d.rules.fixed" :key="`f:${v.key}`" class="box-row violation">
            <div class="vhead">
              <span class="tag mended">mends</span>
              <code class="mono small">{{ v.rule }}</code>
            </div>
            <p v-if="v.why" class="muted small why">{{ v.why }}</p>
          </li>
        </ul>
      </section>

      <nav class="tabs" aria-label="Comparison views">
        <RouterLink :to="graphCompareLink(repoRef, '', { base: base === defaultBranch ? undefined : base, head })" class="tab" :aria-current="view === 'impact' ? 'page' : undefined">
          <Icon name="package-dependents" />Impact on {{ base }}
        </RouterLink>
        <RouterLink
          :to="graphCompareLink(repoRef, '', { base: base === defaultBranch ? undefined : base, head, view: 'changes' })"
          class="tab"
          :aria-current="view === 'changes' ? 'page' : undefined"
        >
          <Icon name="diff" />Graph changes
          <span v-if="d" class="counter">{{ formatCount(d.nodes.added + d.nodes.removed + d.nodes.changed) }}</span>
        </RouterLink>
      </nav>

      <template v-if="view === 'impact'">
        <Loading v-if="impact.loading && !impact.data" />
        <ImpactView v-else-if="impact.data" :repo="repoRef" :impact="impact.data" />
      </template>
      <Loading v-else-if="diff.loading && !d" />
      <template v-else-if="d">
        <p v-if="d.capped" class="muted small">The first {{ LIMIT }} changes of each kind are listed; the counts are complete.</p>
        <div class="columns">
          <section class="box" aria-labelledby="cmp-nodes-h">
            <header class="box-header">
              <h2 id="cmp-nodes-h" class="h">Declarations</h2>
              <span class="counter">{{ d.node_changes.length }}</span>
            </header>
            <p v-if="!d.node_changes.length" class="box-empty">No declarations differ.</p>
            <ul v-else class="list">
              <li v-for="c in d.node_changes" :key="`${c.change}:${c.key}`" class="box-row nchange">
                <span class="mark" :class="c.change" :title="c.change">{{ CHANGE_ICON[c.change] ?? "?" }}</span>
                <span class="tag tag-outline kind">{{ kindLabel(c.kind) }}</span>
                <div class="what">
                  <RouterLink :to="nodeLink(c)" class="name ellipsis" :title="c.key">{{ keyName(c.key) }}</RouterLink>
                  <span class="muted small mono ellipsis">{{ c.file }}</span>
                  <template v-if="c.change === 'changed'">
                    <code v-if="c.old_signature && c.old_signature !== c.new_signature" class="mono small sig del-line">{{ c.old_signature }}</code>
                    <code v-if="c.new_signature && c.old_signature !== c.new_signature" class="mono small sig add-line">{{ c.new_signature }}</code>
                    <span v-if="c.fields?.length" class="muted small">{{ c.fields.join(", ") }} changed</span>
                  </template>
                </div>
              </li>
            </ul>
          </section>
          <div class="stack">
            <section class="box" aria-labelledby="cmp-files-h">
              <header class="box-header">
                <h2 id="cmp-files-h" class="h">Files</h2>
                <span class="counter">{{ d.files.length }}</span>
              </header>
              <p v-if="!d.files.length" class="box-empty">No files' declarations differ.</p>
              <ul v-else class="list">
                <li v-for="f in d.files" :key="f.file" class="box-row fchange">
                  <RouterLink :to="blobLink(repoRef, f.added && !f.removed ? head : f.removed && !f.added && !f.changed ? base : head, f.file)" class="mono small ellipsis">
                    {{ f.file }}
                  </RouterLink>
                  <span class="small nowrap">
                    <span v-if="f.added" class="add">+{{ f.added }}</span> <span v-if="f.removed" class="del">−{{ f.removed }}</span>
                    <span v-if="f.changed" class="chg">~{{ f.changed }}</span>
                  </span>
                </li>
              </ul>
            </section>
            <section class="box" aria-labelledby="cmp-edges-h">
              <header class="box-header">
                <h2 id="cmp-edges-h" class="h">Edges</h2>
                <span class="counter">{{ d.edge_changes.length }}</span>
                <span class="muted small hide-mobile">rewired first</span>
              </header>
              <p v-if="!d.edge_changes.length" class="box-empty">No edges differ.</p>
              <ul v-else class="list">
                <li v-for="(e, i) in d.edge_changes" :key="i" class="box-row echange small">
                  <span class="mark" :class="e.change">{{ CHANGE_ICON[e.change] ?? "?" }}</span>
                  <RouterLink :to="graphNodeLink(repoRef, e.src, edgeRef(e))" class="mono ellipsis" :title="e.src">{{ keyName(e.src) }}</RouterLink>
                  <span class="muted nowrap">{{ kindLabel(e.edge_kind) }} <Icon name="arrow-right" :size="12" /></span>
                  <RouterLink :to="graphNodeLink(repoRef, e.dst, edgeRef(e))" class="mono ellipsis" :title="e.dst">{{ keyName(e.dst) }}</RouterLink>
                  <span v-if="e.rewired" class="tag" title="Between code on both branches: a dependency made or dropped">rewired</span>
                </li>
              </ul>
            </section>
          </div>
        </div>
      </template>
    </template>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pick {
  display: flex;
  flex-wrap: wrap;
  align-items: end;
  gap: var(--space-3);
  padding: var(--space-3);
}

.field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 180px;
}

.strong {
  font-weight: var(--font-weight-semibold);
}

.hint {
  margin: 0;
}

.wrap {
  flex-wrap: wrap;
}

.stats {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-6);
  margin: 0;
}

.stats dd {
  display: flex;
  gap: 0.4em;
  margin: 0;
  font-size: var(--font-size-lg);
  font-weight: var(--font-weight-semibold);
}

.add {
  color: var(--color-diff-stat-add);
}

.del {
  color: var(--color-diff-stat-del);
}

.chg {
  color: var(--color-attention-text);
}

.note {
  display: flex;
  align-items: center;
  gap: 6px;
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

.violation {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 4px;
}

.vhead {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.why {
  margin: 0;
}

.broken {
  background: var(--color-danger-bg);
  color: #fff;
}

.mended {
  background: var(--color-state-open-bg);
  color: var(--color-state-open-text);
}

.tabs {
  display: flex;
  gap: var(--space-1);
  border-bottom: var(--border-width) solid var(--color-border-default);
  overflow-x: auto;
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

.nchange {
  display: flex;
  align-items: flex-start;
  gap: var(--space-2);
}

.mark {
  flex: none;
  width: 1.2em;
  text-align: center;
  font-family: var(--font-mono);
  font-weight: var(--font-weight-semibold);
}

.mark.added {
  color: var(--color-diff-stat-add);
}

.mark.removed {
  color: var(--color-diff-stat-del);
}

.mark.changed {
  color: var(--color-attention-text);
}

.kind {
  flex: none;
  min-width: 72px;
  justify-content: center;
}

.what {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
  flex: 1;
}

.name {
  font-weight: var(--font-weight-medium);
}

.sig {
  overflow-wrap: anywhere;
  padding: 0 4px;
  border-radius: var(--radius-default);
}

.del-line {
  background: var(--color-diff-del-line);
}

.add-line {
  background: var(--color-diff-add-line);
}

.fchange {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
}

.echange {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
}

.echange .nowrap,
.echange .mark,
.echange .tag {
  flex: none;
}
</style>
