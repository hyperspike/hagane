<script setup lang="ts">
import { computed, ref, shallowRef } from 'vue'
import { useRoute } from 'vue-router'
import { api, call, ApiError, toApiError } from '@/api/client'
import type { Impact, Neighbor } from '@/api/types'
import { useAsync, qs } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { useGraphRef, graphQuery, graphLinkQuery, where } from '@/lib/graph'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import GraphNav from '@/components/GraphNav.vue'
import NodeLink from '@/components/NodeLink.vue'
import ImpactDetails from '@/components/ImpactDetails.vue'

const route = useRoute()
const g = useGraphRef()
const node = computed(() => qs(route.query.node))
// Declared before useAsync, which runs its loader (and resets these) at once.
const affected = shallowRef<Impact | null>(null)
const affectedError = ref<ApiError | null>(null)
const affectedLoading = ref(false)
const source = shallowRef<{ text: string; file: string; start: number; end: number; truncated: boolean; note: string } | null>(null)
const sourceError = ref<ApiError | null>(null)
const { data, error, loading } = useAsync(
  () => {
    affected.value = null
    source.value = null
    sourceError.value = null
    return call(api.GET('/graph/node', { params: { query: { ...graphQuery(g.value), node: node.value } } }))
  },
  () => JSON.stringify(g.value) + node.value,
)
useTitle(() => data.value?.node.node.name || node.value || 'Node')
const n = computed(() => data.value?.node.node)

async function loadAffected() {
  affectedLoading.value = true
  affectedError.value = null
  try {
    affected.value = (await call(api.GET('/graph/affected', { params: { query: { ...graphQuery(g.value), node: n.value?.key ?? node.value } } }))).impact
  } catch (e) {
    affectedError.value = e instanceof ApiError ? e : toApiError(e)
  } finally {
    affectedLoading.value = false
  }
}

async function loadSource() {
  sourceError.value = null
  try {
    const s = (await call(api.GET('/graph/source', { params: { query: { ...graphQuery(g.value), node: n.value?.key ?? node.value } } }))).source
    source.value = { text: s.text, file: s.file, start: s.start_line, end: s.end_line, truncated: !!s.truncated, note: s.note ?? '' }
  } catch (e) {
    sourceError.value = e instanceof ApiError ? e : toApiError(e)
  }
}
const nb = (list: Neighbor[] | null | undefined) => list ?? []
</script>

<template>
  <h1>{{ n?.name || node || 'Node' }}</h1>
  <GraphNav :graph="data?.graph" />
  <Loading :loading="loading" />
  <ErrorBanner :error="error">
    <template #candidate="{ node: c }"><NodeLink :node-key="c.key" /> <span class="hint">{{ c.kind }} in <code>{{ where(c.file, c.start_line) }}</code></span></template>
  </ErrorBanner>
  <template v-if="data && n">
    <dl class="prov">
      <dt>Key</dt><dd><code>{{ n.key }}</code></dd>
      <dt>Kind</dt><dd>{{ n.kind }}<template v-if="n.language"> · {{ n.language }}</template></dd>
      <template v-if="n.qualified_name"><dt>Qualified name</dt><dd><code>{{ n.qualified_name }}</code></dd></template>
      <dt>Where</dt><dd><code>{{ where(n.file, n.start_line) }}</code><template v-if="n.end_line && n.end_line !== n.start_line">–{{ n.end_line }}</template></dd>
      <template v-if="n.signature"><dt>Signature</dt><dd><code>{{ n.signature }}</code></dd></template>
      <template v-if="n.summary"><dt>Summary</dt><dd>{{ n.summary }}</dd></template>
      <dt>Degree</dt><dd>{{ n.degree }}<template v-if="n.hub_score !== undefined"> · hub score {{ n.hub_score.toFixed(3) }}</template></dd>
      <template v-if="n.community !== undefined"><dt>Community</dt><dd><RouterLink :to="{ path: '/graph/explore', query: graphLinkQuery(g, { community: String(n.community) }) }">#{{ n.community }}</RouterLink></dd></template>
      <template v-if="n.test"><dt>Test</dt><dd>{{ n.test.kind }}<template v-if="n.test.framework"> · {{ n.test.framework }}</template><template v-if="n.test.id"> · <code>{{ n.test.id }}</code></template></dd></template>
    </dl>
    <div class="button-row">
      <RouterLink class="button" :to="{ path: '/graph/explore', query: graphLinkQuery(g, { node: n.key }) }">Explore neighbourhood</RouterLink>
      <button type="button" @click="loadSource">Show source</button>
      <button type="button" :disabled="affectedLoading" @click="loadAffected">What is affected?</button>
    </div>
    <ErrorBanner :error="sourceError" />
    <template v-if="source">
      <h2>Source</h2>
      <p class="meta"><code>{{ source.file }}:{{ source.start }}–{{ source.end }}</code><span v-if="source.truncated" class="badge warn">truncated</span><span v-if="source.note">{{ source.note }}</span></p>
      <pre class="source">{{ source.text }}</pre>
    </template>

    <h2>Outgoing</h2>
    <table v-if="nb(data.node.outgoing).length">
      <thead><tr><th scope="col">Edge</th><th scope="col">To</th><th scope="col">Kind</th><th scope="col">Where</th><th scope="col">Provenance</th></tr></thead>
      <tbody><tr v-for="(x, i) in nb(data.node.outgoing)" :key="i"><td>{{ x.edge_kind }}</td><td><NodeLink :node-key="x.node.key" /></td><td>{{ x.node.kind }}</td><td><code>{{ where(x.node.file, x.line ?? x.node.start_line) }}</code></td><td>{{ x.provenance }} ({{ x.confidence }})</td></tr></tbody>
    </table>
    <p v-else class="empty">No outgoing edges.</p>
    <h2>Incoming</h2>
    <table v-if="nb(data.node.incoming).length">
      <thead><tr><th scope="col">Edge</th><th scope="col">From</th><th scope="col">Kind</th><th scope="col">Where</th><th scope="col">Provenance</th></tr></thead>
      <tbody><tr v-for="(x, i) in nb(data.node.incoming)" :key="i"><td>{{ x.edge_kind }}</td><td><NodeLink :node-key="x.node.key" /></td><td>{{ x.node.kind }}</td><td><code>{{ where(x.node.file, x.line ?? x.node.start_line) }}</code></td><td>{{ x.provenance }} ({{ x.confidence }})</td></tr></tbody>
    </table>
    <p v-else class="empty">No incoming edges.</p>
    <ImpactDetails :groups="data.node.groups" />

    <Loading :loading="affectedLoading" />
    <ErrorBanner :error="affectedError" />
    <template v-if="affected">
      <h2>Affected</h2>
      <p>{{ affected.dependents?.length ?? 0 }} dependents in {{ affected.files?.length ?? 0 }} files.<template v-if="affected.capped"> The list hit its limit.</template></p>
      <table v-if="affected.files?.length">
        <thead><tr><th scope="col">File</th><th scope="col">Nodes</th></tr></thead>
        <tbody><tr v-for="f in affected.files" :key="f.path"><td><code>{{ f.path }}</code></td><td>{{ f.nodes }}</td></tr></tbody>
      </table>
      <ImpactDetails :tests="affected.tests" :test-runs="affected.test_runs" :tests-capped="affected.tests_capped" :changes-with="affected.changes_with" :monitors="affected.monitors" :level="3" />
    </template>
  </template>
</template>
