<script setup lang="ts">
// Asking a branch's graph a question (queryGraph): the nodes whose names
// match its words, expanded along their edges best first within a token
// budget, with source quoted where asked. It is what an agent reads; here
// the answer's keys are links, and the text can be copied for an agent.
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { formatCount, isNoGraph, keyName, kindLabel, parseAnswer } from "@/lib/graph";
import { queryParam, useGraphRef } from "@/lib/graphref";
import { blobLink, graphAskLink, graphNodeLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const BUDGETS = [1000, 2000, 4000, 8000];

const router = useRouter();
const { route, repoRef, repo, gitRef } = useGraphRef();
const q = computed(() => queryParam(route.query.q));
const budget = computed(() => {
  const b = Number(queryParam(route.query.budget));
  return BUDGETS.includes(b) ? b : 2000;
});
const snippets = computed(() => queryParam(route.query.snippets) !== "false");
const mode = computed(() => (queryParam(route.query.mode) === "dfs" ? "dfs" : "best"));

const qField = ref("");
const budgetField = ref(2000);
const snippetsField = ref(true);
const modeField = ref<"best" | "dfs">("best");
watch(
  [q, budget, snippets, mode],
  () => ((qField.value = q.value), (budgetField.value = budget.value), (snippetsField.value = snippets.value), (modeField.value = mode.value)),
  { immediate: true },
);
const submit = () =>
  void router.push(
    graphAskLink(repoRef.value, gitRef.value, {
      q: qField.value.trim(),
      budget: budgetField.value === 2000 ? undefined : String(budgetField.value),
      snippets: snippetsField.value ? undefined : "false",
      mode: modeField.value === "best" ? undefined : modeField.value,
    }),
  );

const answer = useLoad(
  () => [repoRef.value, gitRef.value, q.value, budget.value, snippets.value, mode.value],
  () =>
    q.value
      ? call(
          api.GET("/repos/{owner}/{repo}/graph/query", {
            params: { path: repoRef.value, query: { ref: gitRef.value, q: q.value, budget: budget.value, snippets: snippets.value, mode: mode.value } },
          }),
        )
      : Promise.resolve(undefined),
);
const parsed = computed(() => (answer.data ? parseAnswer(answer.data.text) : undefined));
const matched = computed(() => new Map((answer.data?.seeds ?? []).map((s) => [s.key, s.match])));
// What the page couldn't lay out: shown as the raw answer instead.
const raw = computed(() => !!parsed.value && !parsed.value.nodes.length && !!answer.data?.text.trim());
const node = (k: string) => graphNodeLink(repoRef.value, k, gitRef.value);

const copied = ref(false);
async function copy() {
  if (!answer.data) return;
  await navigator.clipboard.writeText(answer.data.text);
  copied.value = true;
  setTimeout(() => (copied.value = false), 2000);
}
</script>

<template>
  <div class="container page stack">
    <GraphNav :repo="repoRef" :git-ref="gitRef" :default-branch="repo.data?.default_branch" page="ask" />
    <form class="box ask" @submit.prevent="submit">
      <label class="field">
        <span class="small strong">Question</span>
        <input v-model="qField" class="input" type="search" placeholder="How are ingest edges validated?" required maxlength="500" />
      </label>
      <div class="options small">
        <label class="ctl">
          <span class="muted">Length</span>
          <select v-model.number="budgetField" class="input input-small">
            <option v-for="b in BUDGETS" :key="b" :value="b">about {{ formatCount(b) }} tokens</option>
          </select>
        </label>
        <label class="ctl">
          <span class="muted">Follow</span>
          <select v-model="modeField" class="input input-small">
            <option value="best">the most relevant edges</option>
            <option value="dfs">each chain to its end</option>
          </select>
        </label>
        <label class="ctl"><input v-model="snippetsField" type="checkbox" /> Quote source</label>
        <span class="spacer" />
        <button type="submit" class="btn btn-primary">Ask</button>
      </div>
    </form>

    <GraphEmpty v-if="isNoGraph(answer.error)" :branch="gitRef" />
    <ErrorState v-else-if="answer.error" :error="answer.error" />
    <Loading v-else-if="answer.loading && !answer.data" />
    <template v-else-if="answer.data && parsed">
      <div class="meta small muted">
        <span>{{ formatCount(answer.data.nodes) }} nodes, {{ formatCount(answer.data.edges) }} edges, about {{ formatCount(answer.data.tokens) }} tokens</span>
        <span v-if="answer.data.capped">· the length ran out before the answer did</span>
        <span v-if="answer.data.semantic">· matched by meaning as well as name</span>
        <span class="spacer" />
        <button type="button" class="btn btn-small" @click="copy"><Icon name="copy" />{{ copied ? "Copied" : "Copy for an agent" }}</button>
      </div>
      <p v-if="!answer.data.nodes" class="box box-empty">Nothing in the graph matches the question's words. Try the names the code uses.</p>
      <pre v-else-if="raw" class="box raw"><code>{{ answer.data.text }}</code></pre>
      <template v-else>
        <section class="box" aria-labelledby="ans-nodes-h">
          <header class="box-header">
            <h2 id="ans-nodes-h" class="h">Relevant code</h2>
            <span class="counter">{{ parsed.nodes.length }}</span>
          </header>
          <ul class="list">
            <li v-for="n in parsed.nodes" :key="n.key" class="box-row ans-node">
              <span class="tag tag-outline kind">{{ kindLabel(n.kind) }}</span>
              <div class="what">
                <div class="name-row">
                  <RouterLink :to="node(n.key)" class="name ellipsis" :title="n.key">{{ keyName(n.key) }}</RouterLink>
                  <span v-if="matched.get(n.key)" class="tag match" :title="`Matched the question's word “${matched.get(n.key)}”`">{{ matched.get(n.key) }}</span>
                </div>
                <RouterLink :to="blobLink(repoRef, gitRef, n.file, n.line)" class="muted small mono ellipsis">{{ n.file }}<template v-if="n.line">:{{ n.line }}</template></RouterLink>
                <code v-if="n.text" class="mono small sig">{{ n.text }}</code>
              </div>
            </li>
          </ul>
        </section>
        <section v-for="s in parsed.sources" :key="s.key" class="box" :aria-label="`Source of ${keyName(s.key)}`">
          <header class="box-header">
            <Icon name="code" class="secondary" />
            <RouterLink :to="node(s.key)" class="strong">{{ keyName(s.key) }}</RouterLink>
            <RouterLink :to="blobLink(repoRef, gitRef, s.file, s.start)" class="muted small mono ellipsis">{{ s.file }}:{{ s.start }}–{{ s.end }}</RouterLink>
          </header>
          <div class="code-scroll">
            <table class="code-table">
              <tbody>
                <tr v-for="(l, i) in s.lines" :key="i">
                  <td class="code-num">
                    <RouterLink :to="blobLink(repoRef, gitRef, s.file, s.start + i)">{{ s.start + i }}</RouterLink>
                  </td>
                  <td class="code-line">{{ l }}</td>
                </tr>
              </tbody>
            </table>
          </div>
          <p v-for="o in s.omitted" :key="o" class="box-row muted small omitted">
            {{ o.replace(/:.*$/, "") }} —
            <RouterLink :to="graphNodeLink(repoRef, s.key, gitRef, 'source')">see all its source</RouterLink>
          </p>
        </section>
        <section v-if="parsed.edges.length" class="box" aria-labelledby="ans-edges-h">
          <header class="box-header">
            <h2 id="ans-edges-h" class="h">How they connect</h2>
            <span class="counter">{{ parsed.edges.length }}</span>
          </header>
          <ul class="list">
            <li v-for="(e, i) in parsed.edges" :key="i" class="box-row edge small">
              <RouterLink :to="node(e.src)" class="mono ellipsis" :title="e.src">{{ keyName(e.src) }}</RouterLink>
              <span class="muted nowrap">{{ kindLabel(e.kind) }} <Icon name="arrow-right" :size="12" /></span>
              <RouterLink :to="node(e.dst)" class="mono ellipsis" :title="e.dst">{{ keyName(e.dst) }}</RouterLink>
              <span v-if="e.note" class="muted nowrap">({{ e.note }})</span>
            </li>
          </ul>
        </section>
        <pre v-if="parsed.other.length" class="box raw small"><code>{{ parsed.other.join("\n") }}</code></pre>
        <p v-if="answer.data.source_note" class="muted small">{{ answer.data.source_note }}</p>
      </template>
    </template>
    <p v-else class="muted small hint">
      Ask in words, or name the things you're after. The graph finds the declarations whose names match and follows their edges, the same answer an agent gets
      over MCP.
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

.field {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.strong {
  font-weight: var(--font-weight-semibold);
}

.options,
.meta {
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

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.ans-node {
  display: flex;
  align-items: flex-start;
  gap: var(--space-3);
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

.name-row {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
}

.name {
  font-weight: var(--font-weight-medium);
}

.match {
  flex: none;
}

.sig {
  overflow-wrap: anywhere;
  color: var(--color-text-secondary);
}

.code-scroll {
  overflow-x: auto;
  padding-block: 6px;
}

.omitted {
  margin: 0;
}

.edge {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
}

.raw {
  margin: 0;
  padding: var(--space-3);
  overflow-x: auto;
  white-space: pre-wrap;
  font-family: var(--font-mono);
  font-size: var(--font-size-code);
}

.hint {
  margin: 0;
}
</style>
