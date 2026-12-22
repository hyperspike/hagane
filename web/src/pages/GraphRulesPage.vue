<script setup lang="ts">
// The repo's architecture rules (.codeboard/rules) checked against a
// branch's graph (checkGraphRules): which hold, which are broken and by
// what import chain, and with a baseline branch, which breaks are new.
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import type { GraphRuleResult } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import ImportChain from "@/components/graph/ImportChain.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { plural } from "@/lib/format";
import { isNoGraph } from "@/lib/graph";
import { queryParam, useGraphBranches, useGraphRef } from "@/lib/graphref";
import { blobLink, graphRulesLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const RULES_PATH = ".codeboard/rules";
const router = useRouter();
const { route, repoRef, repo, gitRef } = useGraphRef();
const baseline = computed(() => queryParam(route.query.baseline));
const branches = useGraphBranches();
const limit = ref(20);
watch([gitRef, baseline], () => (limit.value = 20));

const rules = useLoad(
  () => [repoRef.value, gitRef.value, baseline.value, limit.value],
  () =>
    call(
      api.GET("/repos/{owner}/{repo}/graph/rules", {
        params: { path: repoRef.value, query: { ref: gitRef.value, limit: limit.value, ...(baseline.value ? { baseline: baseline.value } : {}) } },
      }),
    ),
);
const r = computed(() => rules.data);
const setBaseline = (e: Event) => {
  const b = (e.target as HTMLSelectElement).value;
  void router.push(graphRulesLink(repoRef.value, gitRef.value, { baseline: b || undefined }));
};
// Broken rules first, then invalid ones, then those that hold, in file order.
const RANK: Record<GraphRuleResult["status"], number> = { violated: 0, invalid: 1, holds: 2 };
const ordered = computed(() => [...(r.value?.rules ?? [])].sort((a, b) => RANK[a.status] - RANK[b.status] || a.line - b.line));
const more = computed(() => (r.value?.rules ?? []).some((x) => (x.violations?.length ?? 0) < x.total) && limit.value < 200);
</script>

<template>
  <div class="container page stack">
    <GraphNav :repo="repoRef" :git-ref="gitRef" :default-branch="repo.data?.default_branch" page="rules" />

    <GraphEmpty v-if="isNoGraph(rules.error)" :branch="isNoGraph(rules.error) && /branch (\S+) has no/.exec(rules.error?.problem?.detail ?? '')?.[1] || gitRef" />
    <ErrorState v-else-if="rules.error" :error="rules.error" />
    <Loading v-else-if="rules.loading && !r" />
    <template v-else-if="r">
      <section class="box" aria-labelledby="rules-h">
        <header class="box-header wrap">
          <Icon name="law" class="secondary" />
          <h2 id="rules-h" class="h">Architecture rules on {{ r.ref }}</h2>
          <span class="spacer" />
          <label class="small ctl">
            <span class="muted">New against</span>
            <select class="input input-small" :value="baseline" @change="setBaseline">
              <option value="">no baseline</option>
              <option v-for="b in (branches.data?.branches ?? []).filter((b) => b.ref !== gitRef)" :key="b.ref" :value="b.ref">{{ b.ref }}</option>
            </select>
          </label>
          <RouterLink :to="blobLink(repoRef, gitRef, RULES_PATH)" class="btn btn-small">{{ RULES_PATH }}</RouterLink>
        </header>
        <div v-if="r.summary.rules" class="box-body">
          <dl class="stats">
            <div>
              <dt class="muted small">Rules</dt>
              <dd>{{ r.summary.rules }}</dd>
            </div>
            <div>
              <dt class="muted small">Hold</dt>
              <dd class="ok">{{ r.summary.holds }}</dd>
            </div>
            <div>
              <dt class="muted small">Broken</dt>
              <dd :class="{ bad: r.summary.violated }">{{ r.summary.violated }}</dd>
            </div>
            <div v-if="r.summary.invalid">
              <dt class="muted small">Invalid</dt>
              <dd class="attention">{{ r.summary.invalid }}</dd>
            </div>
            <div v-if="r.baseline_ref">
              <dt class="muted small">New against {{ r.baseline_ref }}</dt>
              <dd :class="{ bad: r.summary.new_violations }">{{ r.summary.new_violations }}</dd>
            </div>
          </dl>
          <p v-if="r.warning" class="note small attention"><Icon name="alert" :size="12" /> {{ r.warning }}</p>
        </div>
        <div v-else class="box-empty empty">
          <p>{{ r.ref }} has no architecture rules.</p>
          <p class="muted small">
            Add a <code class="mono">{{ RULES_PATH }}</code> file to the repo, one rule a line, such as
            <code class="mono">forbid internal/store/** -&gt; internal/server</code> or <code class="mono">acyclic internal/**</code>, and every build checks them.
          </p>
        </div>
      </section>

      <ul v-if="ordered.length" class="rules">
        <li v-for="x in ordered" :key="x.line" class="box rule" :class="x.status">
          <div class="box-row rhead">
            <span class="tag status" :class="x.status">{{ x.status === "holds" ? "holds" : x.status === "violated" ? "broken" : "invalid" }}</span>
            <RouterLink :to="blobLink(repoRef, gitRef, RULES_PATH, x.line)" class="muted small mono line">:{{ x.line }}</RouterLink>
            <code class="mono text">{{ x.text }}</code>
            <span class="spacer" />
            <span v-if="x.status === 'violated'" class="small nowrap">
              {{ plural(x.total, "violation") }}<template v-if="r.baseline_ref">, <strong :class="{ bad: x.new }">{{ x.new }} new</strong></template>
            </span>
          </div>
          <p v-if="x.reason" class="box-row muted small reason">{{ x.reason }}</p>
          <p v-if="x.error" class="box-row small attention reason"><Icon name="alert" :size="12" /> {{ x.error }}</p>
          <ul v-if="x.violations?.length" class="list">
            <li v-for="v in x.violations" :key="v.key" class="box-row violation">
              <div class="vhead small">
                <span v-if="r.baseline_ref && !v.in_baseline" class="tag new">new</span>
                <template v-if="v.members?.length">A cycle through {{ v.members.join(", ") }}</template>
                <template v-else-if="v.from && v.to"><span class="mono">{{ v.from }}</span> reaches <span class="mono">{{ v.to }}</span></template>
              </div>
              <p v-if="v.why" class="muted small why">{{ v.why }}</p>
              <ImportChain v-if="v.path.length" :repo="repoRef" :git-ref="gitRef" :hops="v.path" />
            </li>
          </ul>
          <p v-if="(x.violations?.length ?? 0) < x.total" class="box-row muted small reason">
            {{ x.total - (x.violations?.length ?? 0) }} more not shown.
          </p>
        </li>
      </ul>
      <p v-if="more" class="small">
        <button type="button" class="btn btn-small" :disabled="rules.loading" @click="limit = 200">Show up to 200 violations a rule</button>
      </p>

      <section v-if="r.unmapped.length" class="box" aria-labelledby="unmapped-h">
        <header class="box-header">
          <h2 id="unmapped-h" class="h">Outside every component</h2>
          <span class="counter">{{ r.unmapped.length }}</span>
          <span class="muted small hide-mobile">Modules no component line claims</span>
        </header>
        <p class="box-row mono small unmapped">{{ r.unmapped.join("  ") }}</p>
      </section>
    </template>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.wrap {
  flex-wrap: wrap;
  row-gap: var(--space-2);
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
}

.ok {
  color: var(--color-success-text);
}

.bad {
  color: var(--color-danger-text);
}

.attention {
  color: var(--color-attention-text);
}

.note {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: var(--space-3) 0 0;
}

.empty p {
  margin: 0 0 var(--space-2);
}

.rules {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.rule.violated {
  border-left: 3px solid var(--color-danger-text);
}

.rhead {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.line {
  flex: none;
}

.text {
  overflow-wrap: anywhere;
}

.status.holds {
  background: var(--color-state-open-bg);
  color: var(--color-state-open-text);
}

.status.violated,
.new {
  background: var(--color-danger-bg);
  color: #fff;
}

.status.invalid {
  color: var(--color-attention-text);
}

.reason {
  margin: 0;
  display: flex;
  align-items: center;
  gap: 6px;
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
  flex-wrap: wrap;
  gap: var(--space-2);
}

.why {
  margin: 0;
}

.unmapped {
  margin: 0;
  overflow-wrap: anywhere;
  word-spacing: 0.5em;
}
</style>
