<script setup lang="ts">
// Searching a branch's code, three ways, all at the commit its graph
// reflects: symbols by name (findGraphNodes), lines of text
// (searchGraphCode: fixed strings or POSIX extended expressions, each
// line placed in its declaration), and symbols by meaning
// (searchGraphSemantic, where the server has an embedding model). What
// was asked is in the query, so a search links.
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import NodeList from "@/components/graph/NodeList.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { byFile, formatCount, isNoGraph, keyName, kindLabel, SEARCH_KINDS, searchMode, type SearchMode } from "@/lib/graph";
import { queryList, queryParam, useGraphRef } from "@/lib/graphref";
import { blobLink, graphNodeLink, graphSearchLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const LIMIT = 50;
const TEXT_LIMIT = 200;
const MODES: { id: SearchMode; label: string; icon: "search" | "code" | "light-bulb"; hint: string }[] = [
  { id: "names", label: "Names", icon: "search", hint: "Declarations, files, routes and tables by name" },
  { id: "text", label: "Text", icon: "code", hint: "Lines of code, like grep" },
  { id: "meaning", label: "Meaning", icon: "light-bulb", hint: "Symbols by what they do, in plain words" },
];

const router = useRouter();
const { route, repoRef, repo, gitRef } = useGraphRef();
const mode = computed(() => searchMode(queryParam(route.query.mode)));
const q = computed(() => queryParam(route.query.q));
const kinds = computed(() => queryList(route.query.kind));
const path = computed(() => queryParam(route.query.path));
const regex = computed(() => queryParam(route.query.regex) === "true");
const caseSensitive = computed(() => queryParam(route.query.case) === "true");
const names = computed(() => queryParam(route.query.names) === "true");

// The form's fields, reset from the query when it changes.
const qField = ref("");
const pathField = ref("");
const regexField = ref(false);
const caseField = ref(false);
const namesField = ref(false);
watch(
  [q, path, regex, caseSensitive, names],
  () => {
    qField.value = q.value;
    pathField.value = path.value;
    regexField.value = regex.value;
    caseField.value = caseSensitive.value;
    namesField.value = names.value;
  },
  { immediate: true },
);

type Over = { mode?: SearchMode; q?: string; kind?: string[]; path?: string; regex?: boolean; case?: boolean; names?: boolean };
const go = (o: Over) => {
  const m = o.mode ?? mode.value;
  const flag = (b: boolean | undefined, now: boolean) => ((b ?? now) ? "true" : undefined);
  void router.push(
    graphSearchLink(repoRef.value, gitRef.value, {
      mode: m === "names" ? undefined : m,
      q: o.q ?? q.value,
      kind: m === "text" ? undefined : (o.kind ?? kinds.value),
      path: m === "meaning" ? undefined : (o.path ?? path.value),
      regex: m === "text" ? flag(o.regex, regex.value) : undefined,
      case: m === "text" ? flag(o.case, caseSensitive.value) : undefined,
      names: m === "meaning" ? flag(o.names, names.value) : undefined,
    }),
  );
};
const submit = () => go({ q: qField.value.trim(), path: pathField.value.trim(), regex: regexField.value, case: caseField.value, names: namesField.value });
const toggleKind = (k: string) => go({ kind: kinds.value.includes(k) ? kinds.value.filter((x) => x !== k) : [...kinds.value, k] });
const tooShort = computed(() => mode.value === "text" && q.value.length > 0 && q.value.length < 2);

const nameResults = useLoad(
  () => [repoRef.value, gitRef.value, mode.value, q.value, kinds.value.join(","), path.value],
  () =>
    mode.value === "names" && q.value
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
const textResults = useLoad(
  () => [repoRef.value, gitRef.value, mode.value, q.value, path.value, regex.value, caseSensitive.value],
  () =>
    mode.value === "text" && q.value.length >= 2
      ? call(
          api.GET("/repos/{owner}/{repo}/graph/grep", {
            params: {
              path: repoRef.value,
              query: {
                ref: gitRef.value,
                pattern: q.value,
                regex: regex.value,
                case_sensitive: caseSensitive.value,
                limit: TEXT_LIMIT,
                ...(path.value ? { path_prefix: path.value } : {}),
              },
            },
          }),
        )
      : Promise.resolve(undefined),
);
const meaningResults = useLoad(
  () => [repoRef.value, gitRef.value, mode.value, q.value, kinds.value.join(","), names.value],
  () =>
    mode.value === "meaning" && q.value
      ? call(
          api.GET("/repos/{owner}/{repo}/graph/search", {
            params: { path: repoRef.value, query: { ref: gitRef.value, q: q.value, limit: LIMIT, names: names.value, ...(kinds.value.length ? { kind: kinds.value } : {}) } },
          }),
        )
      : Promise.resolve(undefined),
);
const active = computed(() => (mode.value === "names" ? nameResults : mode.value === "text" ? textResults : meaningResults));
const unavailable = computed(() => meaningResults.error?.status === 503);
const fileRuns = computed(() => byFile(textResults.data?.matches ?? []));
</script>

<template>
  <div class="container page stack">
    <GraphNav :repo="repoRef" :git-ref="gitRef" :default-branch="repo.data?.default_branch" page="search" />
    <form class="box search" role="search" @submit.prevent="submit">
      <div class="modes" role="group" aria-label="Search by">
        <button
          v-for="m in MODES"
          :key="m.id"
          type="button"
          class="btn btn-small mode"
          :aria-pressed="mode === m.id"
          :title="m.hint"
          @click="go({ mode: m.id, q: qField.trim() })"
        >
          <Icon :name="m.icon" />{{ m.label }}
        </button>
      </div>
      <div class="fields">
        <label class="field grow">
          <span class="small strong">{{ mode === "names" ? "Name" : mode === "text" ? (regexField ? "Pattern" : "Text") : "What it does" }}</span>
          <input
            v-model="qField"
            class="input"
            :class="{ mono: mode === 'text' }"
            type="search"
            :placeholder="
              mode === 'names' ? 'A name, qualified name or key fragment' : mode === 'text' ? (regexField ? 'func \\(s \\*Server\\) Get[A-Z]' : 'graph_not_built') : 'checks a branch name is valid'
            "
            required
            :minlength="mode === 'text' ? 2 : 1"
            :maxlength="mode === 'meaning' ? 500 : 200"
          />
        </label>
        <label v-if="mode !== 'meaning'" class="field">
          <span class="small strong">Under path</span>
          <input v-model="pathField" class="input mono" type="text" placeholder="internal/server/" maxlength="1000" />
        </label>
        <button type="submit" class="btn btn-primary">Search</button>
      </div>
      <div v-if="mode === 'text'" class="kinds small">
        <label class="ctl"><input v-model="regexField" type="checkbox" /> Regular expression</label>
        <label class="ctl"><input v-model="caseField" type="checkbox" /> Match case</label>
      </div>
      <div v-else class="kinds" role="group" aria-label="Kinds">
        <span class="small muted">Kinds</span>
        <button v-for="k in SEARCH_KINDS" :key="k" type="button" class="btn btn-small chip" :aria-pressed="kinds.includes(k)" @click="toggleKind(k)">
          {{ kindLabel(k) }}
        </button>
        <button v-if="kinds.length" type="button" class="link-button small" @click="go({ kind: [] })">Any kind</button>
        <label v-if="mode === 'meaning'" class="ctl small names"><input v-model="namesField" type="checkbox" /> Match names too</label>
      </div>
    </form>

    <p v-if="tooShort" class="muted small hint">Search for at least two characters.</p>
    <p v-else-if="!q" class="muted small hint">
      <template v-if="mode === 'names'">Search the {{ gitRef }} graph's declarations, files, routes and tables by name. Then open one for what it uses, what uses it and its source.</template>
      <template v-else-if="mode === 'text'">Search the lines of {{ gitRef }}'s code as its graph reflects it, each match placed in the declaration it falls in.</template>
      <template v-else>Describe what the code does, and the graph finds the symbols closest in meaning, whatever they're called.</template>
    </p>
    <GraphEmpty v-else-if="isNoGraph(active.error)" :branch="gitRef" />
    <div v-else-if="unavailable" class="box box-empty" role="status">
      <p class="empty-p">Search by meaning isn't set up on this server.</p>
      <p class="muted small empty-p">It needs an embedding model. Search by name or by text finds most things meanwhile.</p>
    </div>
    <ErrorState v-else-if="active.error" :error="active.error" />
    <Loading v-else-if="active.loading && !active.data" />

    <section v-else-if="mode === 'names' && nameResults.data" class="box" aria-labelledby="results-h">
      <header class="box-header">
        <h2 id="results-h" class="h">Matches for “{{ q }}”</h2>
        <span class="counter">{{ nameResults.data.nodes.length >= LIMIT ? `${formatCount(LIMIT)}+` : nameResults.data.nodes.length }}</span>
      </header>
      <p v-if="nameResults.data.approximate && nameResults.data.nodes.length" class="box-row approx small" role="note">
        <Icon name="info" />Nothing is named that, so these are close matches: check them before relying on them.
      </p>
      <p v-if="!nameResults.data.nodes.length" class="box-empty">
        Nothing in the graph matches “{{ q }}”<template v-if="kinds.length || path"> with these filters</template>.
        <button type="button" class="link-button" @click="go({ mode: 'text' })">Search the text instead</button>
      </p>
      <NodeList v-else v-slot="{ node }" :repo="repoRef" :git-ref="gitRef" :nodes="nameResults.data.nodes">
        <span v-if="node.similarity !== undefined" class="muted small">{{ Math.round(node.similarity * 100) }}% alike</span>
        <span v-if="node.degree" class="muted small" :title="`${node.degree} edges`">{{ formatCount(node.degree) }} edges</span>
      </NodeList>
    </section>

    <section v-else-if="mode === 'text' && textResults.data" class="box" aria-labelledby="results-h">
      <header class="box-header">
        <h2 id="results-h" class="h">Lines matching <code class="mono">{{ q }}</code></h2>
        <span class="counter">{{ formatCount(textResults.data.matches.length) }}{{ textResults.data.capped ? "+" : "" }}</span>
        <span class="muted small">in {{ textResults.data.files }} {{ textResults.data.files === 1 ? "file" : "files" }}</span>
      </header>
      <p v-if="!textResults.data.matches.length" class="box-empty">No line of {{ gitRef }}'s code matches.</p>
      <div v-for="g in fileRuns" :key="g.file" class="file-run">
        <RouterLink :to="blobLink(repoRef, gitRef, g.file)" class="box-row file-head mono small">{{ g.file }}</RouterLink>
        <table class="code-table">
          <tbody>
            <tr v-for="m in g.matches" :key="m.line">
              <td class="code-num">
                <RouterLink :to="blobLink(repoRef, gitRef, m.file, m.line)">{{ m.line }}</RouterLink>
              </td>
              <td class="code-line">{{ m.text }}</td>
              <td class="in">
                <RouterLink v-if="m.node" :to="graphNodeLink(repoRef, m.node, gitRef)" class="small ellipsis" :title="m.node">{{ keyName(m.node) }}</RouterLink>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-if="textResults.data.capped" class="box-row muted small">More lines match than are shown: narrow the path or the text.</p>
    </section>

    <section v-else-if="mode === 'meaning' && meaningResults.data" class="box" aria-labelledby="results-h">
      <header class="box-header">
        <h2 id="results-h" class="h">Closest to “{{ q }}”</h2>
        <span class="counter">{{ meaningResults.data.nodes.length }}</span>
        <span class="spacer" />
        <span class="muted small hide-mobile">{{ meaningResults.data.model }}</span>
      </header>
      <p v-if="meaningResults.data.pending_embeddings" class="box-row approx small" role="note">
        <Icon name="clock" />{{ formatCount(meaningResults.data.pending_embeddings) }} symbols changed recently and can't match yet.
      </p>
      <p v-if="!meaningResults.data.nodes.length" class="box-empty">Nothing is close enough in meaning. Try other words, or match names too.</p>
      <NodeList v-else v-slot="{ node }" :repo="repoRef" :git-ref="gitRef" :nodes="meaningResults.data.nodes">
        <span v-if="node.similarity !== undefined" class="muted small">{{ Math.round(node.similarity * 100) }}% close</span>
        <span v-else class="muted small">by name</span>
      </NodeList>
    </section>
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

.modes {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.mode[aria-pressed="true"] {
  background: var(--color-surface-box-header);
  font-weight: var(--font-weight-semibold);
  box-shadow: inset 0 -2px 0 var(--color-accent-bg);
}

.ctl {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.names {
  margin-left: var(--space-2);
}

.empty-p {
  margin: 0 0 var(--space-2);
}

.file-run + .file-run {
  border-top: var(--border-width) solid var(--color-border-default);
}

.file-head {
  display: block;
  background: var(--color-surface-box-header);
  font-weight: var(--font-weight-medium);
}

.in {
  width: 1%;
  max-width: 220px;
  padding: 0 12px !important;
  text-align: right;
  white-space: nowrap;
}

.in a {
  display: inline-block;
  max-width: 220px;
  vertical-align: bottom;
}

.hint {
  margin: 0;
}
</style>
