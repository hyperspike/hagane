<script setup lang="ts">
import { computed } from 'vue'
import { api, call } from '@/api/client'
import { useAsync } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { useGraphRef, graphQuery, graphLinkQuery, where } from '@/lib/graph'
import { apiURL } from '@/lib/base'
import { fixed } from '@/lib/format'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import GraphNav from '@/components/GraphNav.vue'
import GraphPicker from '@/components/GraphPicker.vue'
import NodeTable from '@/components/NodeTable.vue'
import NodeLink from '@/components/NodeLink.vue'

const g = useGraphRef()
const { data, error, loading } = useAsync(
  () => call(api.GET('/graph/report', { params: { query: graphQuery(g.value) } })),
  () => JSON.stringify(g.value),
)
useTitle(() => (data.value ? `Graph report · ${data.value.graph.repo}@${data.value.graph.ref}` : 'Graph report'))
const r = computed(() => data.value?.report)
const nodeKinds = computed(() => Object.entries(r.value?.stats.nodes_by_kind ?? {}).sort((a, b) => b[1] - a[1]))
const totalNodes = computed(() => nodeKinds.value.reduce((s, [, n]) => s + n, 0))
const markdownURL = computed(() => apiURL('/graph/report/markdown', graphQuery(g.value)))
const argText = (a: Record<string, unknown> | null) => (a ? JSON.stringify(a) : '{}')
</script>

<template>
  <h1>Graph report</h1>
  <GraphNav :graph="data?.graph" />
  <GraphPicker />
  <p v-if="!g.scope" class="empty">Choose a scope and repository above, or pick one from <RouterLink to="/graphs">all graphs</RouterLink>.</p>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="r && data">
    <p v-if="r.refreshing" class="notice">
      This report was stored before the latest dependency resolutions; the graph worker is refreshing its hubs and communities.
    </p>
    <p><a :href="markdownURL" download="GRAPH_REPORT.md">Download GRAPH_REPORT.md</a> <span class="hint">to commit it to the repository.</span></p>
    <h2>Size</h2>
    <p>{{ r.stats.files }} files, {{ totalNodes }} nodes, {{ (r.stats.edges_by_kind ?? []).reduce((s, e) => s + e.edges, 0) }} edges.</p>
    <div class="two">
      <table>
        <caption>Nodes by kind</caption>
        <thead><tr><th scope="col">Kind</th><th scope="col">Nodes</th></tr></thead>
        <tbody><tr v-for="[k, n] in nodeKinds" :key="k"><td>{{ k }}</td><td>{{ n }}</td></tr></tbody>
      </table>
      <table>
        <caption>Edges by kind</caption>
        <thead><tr><th scope="col">Kind</th><th scope="col">Provenance</th><th scope="col">Edges</th></tr></thead>
        <tbody><tr v-for="e in r.stats.edges_by_kind ?? []" :key="e.kind + e.provenance"><td>{{ e.kind }}</td><td>{{ e.provenance }}</td><td>{{ e.edges }}</td></tr></tbody>
      </table>
    </div>

    <h2>Hubs</h2>
    <p class="hint">The most central symbols: changing them affects the most code.</p>
    <NodeTable :nodes="r.hubs" show-score show-community />

    <template v-if="r.hotspots?.length">
      <h2>Hotspots</h2>
      <p class="hint">Complex functions in files that change often: the riskiest code to change.</p>
      <table>
        <thead><tr><th scope="col">Function</th><th scope="col">File</th><th scope="col">Complexity</th><th scope="col">Nesting</th><th scope="col">File commits</th><th scope="col">Score</th></tr></thead>
        <tbody>
          <tr v-for="h in r.hotspots" :key="h.key">
            <td><NodeLink :node-key="h.key" /></td>
            <td><code>{{ where(h.file, h.start_line ?? 0) }}</code></td>
            <td>{{ h.complexity }}</td><td>{{ h.nesting }}</td><td>{{ h.file_commits }}+</td><td>{{ h.score }}</td>
          </tr>
        </tbody>
      </table>
    </template>

    <h2>Communities</h2>
    <table v-if="r.communities?.length">
      <thead><tr><th scope="col">Community</th><th scope="col">Directory</th><th scope="col">Nodes</th><th scope="col">Files</th><th scope="col">Top members</th></tr></thead>
      <tbody>
        <tr v-for="c in r.communities" :key="c.id">
          <td><RouterLink :to="{ path: '/graph/explore', query: graphLinkQuery(g, { community: String(c.id) }) }">{{ c.label }}</RouterLink> <span class="hint">#{{ c.id }}</span></td>
          <td><code>{{ c.directory }}</code></td><td>{{ c.size }}</td><td>{{ c.files }}</td>
          <td><template v-for="(t, i) in c.top ?? []" :key="t"><template v-if="i">, </template><NodeLink :node-key="t" /></template></td>
        </tr>
      </tbody>
    </table>
    <p v-else class="empty">No communities yet.</p>

    <h2>Surprising connections</h2>
    <template v-if="r.surprising_connections?.length">
      <div v-for="(s, i) in r.surprising_connections" :key="i" class="card">
        <p><NodeLink :node-key="s.src.key" /> <span class="badge">{{ s.edge_kind }}</span> <NodeLink :node-key="s.dst.key" /></p>
        <p class="meta">
          <span>{{ s.src.community_label }} → {{ s.dst.community_label }}</span>
          <span>{{ s.provenance }}, confidence {{ s.confidence }}</span>
          <span><code>{{ where(s.file, s.line) }}</code></span>
          <span>{{ s.pair_edges }} edges between them, {{ fixed(s.expected) }} expected</span>
          <span>score {{ fixed(s.score) }}</span>
        </p>
        <p>{{ s.why }}</p>
      </div>
    </template>
    <p v-else class="empty">Nothing surprising.</p>

    <h2>Import cycles</h2>
    <p>{{ r.import_cycles }} import cycle{{ r.import_cycles === 1 ? '' : 's' }}.</p>
    <div v-for="(c, i) in r.cycles ?? []" :key="i" class="card">
      <p><strong>{{ c.size }} members:</strong> <template v-for="(m, j) in c.members" :key="m"><template v-if="j">, </template><code>{{ m }}</code></template></p>
      <ol><li v-for="(h, j) in c.path" :key="j"><code>{{ h.from }}</code> imports <code>{{ h.to }}</code> at <code>{{ where(h.file, h.line) }}</code></li></ol>
    </div>

    <h2>Suggested questions</h2>
    <ul v-if="r.questions?.length" class="questions">
      <li v-for="(qn, i) in r.questions" :key="i">{{ qn.question }}<br><code>{{ qn.tool }} {{ argText(qn.args) }}</code></li>
    </ul>
    <p v-else class="empty">No suggestions.</p>
  </template>
</template>
