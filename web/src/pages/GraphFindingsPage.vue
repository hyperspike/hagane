<script setup lang="ts">
// CI's findings on a branch (listGraphFindings): lint and security results
// uploaded as SARIF, placed in the declarations of the branch's graph.
// Filtered by severity, category, tool, rule and path; with a baseline
// branch, those it doesn't have are marked new. For the repo's writers.
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import FindingList from "@/components/graph/FindingList.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { formatCount, isNoGraph } from "@/lib/graph";
import { queryParam, useGraphBranches, useGraphRef } from "@/lib/graphref";
import { graphFindingsLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const router = useRouter();
const { route, repoRef, repo, gitRef } = useGraphRef();
const branches = useGraphBranches();
type Q = { [k in "severity" | "category" | "tool" | "rule" | "path" | "baseline" | "suppressed"]?: string | undefined };
const q = computed<Q>(() => ({
  severity: queryParam(route.query.severity) || undefined,
  category: queryParam(route.query.category) || undefined,
  tool: queryParam(route.query.tool) || undefined,
  rule: queryParam(route.query.rule) || undefined,
  path: queryParam(route.query.path) || undefined,
  baseline: queryParam(route.query.baseline) || undefined,
  suppressed: queryParam(route.query.suppressed) === "true" ? "true" : undefined,
}));
const go = (over: Q) => void router.push(graphFindingsLink(repoRef.value, gitRef.value, { ...q.value, ...over }));
const pathField = ref("");
watch(() => q.value.path, (p) => (pathField.value = p ?? ""), { immediate: true });
const limit = ref(100);
watch(q, () => (limit.value = 100));

const list = useLoad(
  () => [repoRef.value, gitRef.value, JSON.stringify(q.value), limit.value],
  () =>
    call(
      api.GET("/repos/{owner}/{repo}/graph/findings", {
        params: {
          path: repoRef.value,
          query: {
            ref: gitRef.value,
            limit: limit.value,
            include_suppressed: q.value.suppressed === "true",
            ...(q.value.severity ? { severity: q.value.severity as "error" | "warning" | "note" } : {}),
            ...(q.value.category ? { category: q.value.category as "security" | "correctness" | "style" } : {}),
            ...(q.value.tool ? { tool: q.value.tool } : {}),
            ...(q.value.rule ? { rule: q.value.rule } : {}),
            ...(q.value.path ? { path: q.value.path } : {}),
            ...(q.value.baseline ? { baseline: q.value.baseline } : {}),
          },
        },
      }),
    ),
);
const l = computed(() => list.data);
// Counts are the branch's, per tool and rule, whatever the filters: the
// list itself is what matches.
const capped = computed(() => (l.value?.findings.length ?? 0) >= limit.value);
const filtered = computed(() => Object.entries(q.value).some(([k, v]) => v && k !== "baseline"));
</script>

<template>
  <div class="container page stack">
    <GraphNav :repo="repoRef" :git-ref="gitRef" :default-branch="repo.data?.default_branch" page="findings" />
    <div class="filters small">
      <label class="ctl">
        <span class="muted">Severity</span>
        <select class="input input-small" :value="q.severity ?? ''" @change="go({ severity: ($event.target as HTMLSelectElement).value || undefined })">
          <option value="">any</option>
          <option value="error">error</option>
          <option value="warning">warning</option>
          <option value="note">note</option>
        </select>
      </label>
      <label class="ctl">
        <span class="muted">Category</span>
        <select class="input input-small" :value="q.category ?? ''" @change="go({ category: ($event.target as HTMLSelectElement).value || undefined })">
          <option value="">any</option>
          <option value="security">security</option>
          <option value="correctness">correctness</option>
          <option value="style">style</option>
        </select>
      </label>
      <form class="ctl" @submit.prevent="go({ path: pathField.trim() || undefined })">
        <span class="muted">Path</span>
        <input v-model="pathField" class="input input-small mono" type="text" placeholder="internal/server/" maxlength="1000" aria-label="Under path" />
      </form>
      <label class="ctl">
        <span class="muted">New against</span>
        <select class="input input-small" :value="q.baseline ?? ''" @change="go({ baseline: ($event.target as HTMLSelectElement).value || undefined })">
          <option value="">no baseline</option>
          <option v-for="b in (branches.data?.branches ?? []).filter((b) => b.ref !== gitRef)" :key="b.ref" :value="b.ref">{{ b.ref }}</option>
        </select>
      </label>
      <label class="ctl"><input type="checkbox" :checked="!!q.suppressed" @change="go({ suppressed: ($event.target as HTMLInputElement).checked ? 'true' : undefined })" /> Suppressed too</label>
      <button v-if="filtered" type="button" class="link-button" @click="go({ severity: undefined, category: undefined, tool: undefined, rule: undefined, path: undefined, suppressed: undefined })">
        Clear filters
      </button>
    </div>

    <GraphEmpty v-if="isNoGraph(list.error)" :branch="gitRef" />
    <ErrorState v-else-if="list.error" :error="list.error" />
    <Loading v-else-if="list.loading && !l" />
    <div v-else-if="l" class="columns">
      <section class="box" aria-labelledby="findings-h">
        <header class="box-header">
          <Icon name="shield" class="secondary" />
          <h2 id="findings-h" class="h">Findings on {{ l.ref }}</h2>
          <span class="counter">{{ formatCount(l.findings.length) }}{{ capped ? "+" : "" }}</span>
          <span v-if="l.baseline_ref && l.new !== undefined" class="small" :class="{ bad: l.new }">{{ l.new }} new against {{ l.baseline_ref }}</span>
        </header>
        <p v-for="n in l.not_compared" :key="n.tool" class="box-row muted small note">
          <Icon name="info" :size="12" />{{ n.tool }} isn't compared: {{ n.reason }}
        </p>
        <div v-if="!l.findings.length" class="box-empty">
          <template v-if="filtered">No findings match these filters.</template>
          <template v-else>
            <p class="empty-p">No findings on {{ l.ref }}.</p>
            <p class="muted small empty-p">CI uploads a branch's lint and security results as SARIF, with a token that has the repo:findings scope or a job with security-events: write.</p>
          </template>
        </div>
        <FindingList v-else :repo="repoRef" :git-ref="gitRef" :findings="l.findings" :baseline="l.baseline_ref" />
        <p v-if="capped && limit < 500" class="box-row small more">
          <span class="muted">There are more.</span>
          <button type="button" class="btn btn-small" :disabled="list.loading" @click="limit = 500">Show up to 500</button>
        </p>
      </section>
      <section v-if="l.counts.length" class="box" aria-labelledby="rules-count-h">
        <header class="box-header">
          <h2 id="rules-count-h" class="h">On {{ l.ref }}, by rule</h2>
        </header>
        <ul class="list">
          <li v-for="c in l.counts" :key="`${c.tool}/${c.rule_id}`" class="box-row count-row">
            <button
              type="button"
              class="link-button mono small"
              :aria-pressed="q.tool === c.tool && q.rule === c.rule_id"
              @click="q.tool === c.tool && q.rule === c.rule_id ? go({ tool: undefined, rule: undefined }) : go({ tool: c.tool, rule: c.rule_id })"
            >
              {{ c.rule_id }}
            </button>
            <span class="muted small">{{ c.tool }} · {{ c.category }}</span>
            <span class="spacer" />
            <span class="counter">{{ c.n }}</span>
          </li>
        </ul>
      </section>
    </div>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.filters {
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

.link-button {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  cursor: pointer;
}

.link-button[aria-pressed="true"] {
  font-weight: var(--font-weight-semibold);
  text-decoration: underline;
}

.columns {
  display: grid;
  grid-template-columns: minmax(0, 3fr) minmax(0, 1fr);
  gap: var(--space-4);
  align-items: start;
}

@media (max-width: 1012px) {
  .columns {
    grid-template-columns: minmax(0, 1fr);
  }
}

.bad {
  color: var(--color-danger-text);
  font-weight: var(--font-weight-semibold);
}

.note {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0;
}

.empty-p {
  margin: 0 0 var(--space-2);
}

.more {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  margin: 0;
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.count-row {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}
</style>
