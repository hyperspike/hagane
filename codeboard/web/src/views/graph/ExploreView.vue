<script setup lang="ts">
import { computed, reactive, ref, shallowRef, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, call, q, ApiError, toApiError } from '@/api/client'
import type { CommunityDetail, CommunityGraph, EdgeView, Graph, Impact, Layout, NodeDetail, NodeView, Path } from '@/api/types'
import { qs, qflag } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { useGraphRef, graphQuery, graphLinkQuery, where, communityColor } from '@/lib/graph'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import GraphNav from '@/components/GraphNav.vue'
import GraphPicker from '@/components/GraphPicker.vue'
import GraphCanvas, { type CanvasEdge, type CanvasNode } from '@/components/GraphCanvas.vue'
import NodeTable from '@/components/NodeTable.vue'
import NodeLink from '@/components/NodeLink.vue'
import ImpactDetails from '@/components/ImpactDetails.vue'

const MAX_NODES = 1500

useTitle(() => 'Explore graph')
const route = useRoute()
const router = useRouter()
const g = useGraphRef()
const gq = computed(() => graphQuery(g.value))

const graphInfo = shallowRef<Graph | null>(null)
const error = ref<ApiError | null>(null)
const loading = ref(false)
const capped = ref(false)
const view = ref<'canvas' | 'table'>('canvas')

// What is drawn: the community overview, node neighbourhoods, or the whole
// graph at its stored layout.
const mode = ref<'overview' | 'nodes' | 'whole'>('overview')
const overview = shallowRef<CommunityGraph | null>(null)
const whole = shallowRef<Layout | null>(null)
const wholeLimit = ref(10000)
const nodes = shallowRef(new Map<string, NodeView>())
const edges = shallowRef(new Map<string, EdgeView>())

// The side panel.
const community = shallowRef<CommunityDetail | null>(null)
const selected = ref<string | null>(null)
const detail = shallowRef<NodeDetail | null>(null)
const affected = shallowRef<Impact | null>(null)
const path = shallowRef<Path | null>(null)
const pathTo = ref('')
const panelError = ref<ApiError | null>(null)

const opts = reactive({ depth: 1, direction: 'any' as 'any' | 'out' | 'in' })
const search = reactive({ q: '', semantic: false })
const results = shallowRef<NodeView[] | null>(null)
const filters = reactive({ nodeKinds: new Set<string>(), edgeKinds: new Set<string>(), provenance: new Set<string>() })

async function run<T>(fn: () => Promise<T>, target: typeof error = error): Promise<T | undefined> {
  loading.value = true
  target.value = null
  try {
    return await fn()
  } catch (e) {
    target.value = e instanceof ApiError ? e : toApiError(e)
    return undefined
  } finally {
    loading.value = false
  }
}

async function loadOverview() {
  if (!g.value.scope) return
  const r = await run(() => call(api.GET('/graph/communities/overview', { params: { query: gq.value } })))
  if (!r) return
  graphInfo.value = r.graph
  overview.value = r.overview
  mode.value = 'overview'
  capped.value = false
  clearSelection()
}

async function openCommunity(id: number) {
  const r = await run(() => call(api.GET('/graph/community', { params: { query: { ...gq.value, id } } })), panelError)
  if (!r) return
  graphInfo.value = r.graph
  community.value = r.community
  selected.value = null
  detail.value = null
  if (r.community.capped) capped.value = true
}

async function loadWhole() {
  if (!g.value.scope) return
  const r = await run(() => call(api.GET('/graph/layout', { params: { query: { ...gq.value, limit: wholeLimit.value } } })))
  if (!r) return
  graphInfo.value = r.graph
  whole.value = r.layout
  mode.value = 'whole'
  capped.value = false
  clearSelection()
  router.replace({ query: { ...graphLinkQuery(g.value), whole: '1' } as typeof route.query })
}

function backToCommunities() {
  loadOverview()
  router.replace({ query: graphLinkQuery(g.value) })
}

function edgeKey(e: EdgeView) {
  return `${e.src}\u0000${e.kind}\u0000${e.dst}\u0000${e.line ?? ''}`
}

/** Loads a node's neighbourhood, replacing the drawing or merging into it. */
async function neighbourhood(node: string, merge: boolean) {
  const r = await run(() =>
    call(
      api.GET('/graph/subgraph', {
        params: {
          query: q({
            ...gq.value,
            node,
            depth: opts.depth,
            direction: opts.direction,
            kinds: filters.edgeKinds.size ? [...filters.edgeKinds] : undefined,
          }),
        },
      }),
    ),
  )
  if (!r) return
  graphInfo.value = r.graph
  const ns = merge && mode.value === 'nodes' ? new Map(nodes.value) : new Map<string, NodeView>()
  const es = merge && mode.value === 'nodes' ? new Map(edges.value) : new Map<string, EdgeView>()
  let dropped = false
  for (const n of [r.subgraph.root, ...(r.subgraph.nodes ?? [])]) {
    if (ns.has(n.key)) ns.set(n.key, { ...ns.get(n.key), ...n })
    else if (ns.size < MAX_NODES) ns.set(n.key, n)
    else dropped = true
  }
  for (const e of r.subgraph.edges ?? []) if (ns.has(e.src) && ns.has(e.dst)) es.set(edgeKey(e), e)
  nodes.value = ns
  edges.value = es
  mode.value = 'nodes'
  capped.value = !!r.subgraph.capped || dropped
  await select(r.subgraph.root.key)
}

async function select(key: string) {
  selected.value = key
  affected.value = null
  path.value = null
  const r = await run(() => call(api.GET('/graph/node', { params: { query: { ...gq.value, node: key } } })), panelError)
  if (r && selected.value === key) detail.value = r.node
  const qv: Record<string, unknown> = { ...route.query, node: key }
  delete qv.community
  router.replace({ query: qv as typeof route.query })
}

async function loadAffected() {
  if (!selected.value) return
  const r = await run(() => call(api.GET('/graph/affected', { params: { query: { ...gq.value, node: selected.value ?? '' } } })), panelError)
  if (r) affected.value = r.impact
}

async function findPath() {
  if (!selected.value || !pathTo.value) return
  const r = await run(() => call(api.GET('/graph/path', { params: { query: { ...gq.value, from: selected.value ?? '', to: pathTo.value } } })), panelError)
  if (!r) return
  path.value = r.path
  if (!r.path.found || !r.path.steps?.length) return
  // Draw the path's nodes and the hops between them.
  const ns = new Map(mode.value === 'nodes' ? nodes.value : [])
  const es = new Map(mode.value === 'nodes' ? edges.value : [])
  const steps = r.path.steps
  steps.forEach((s, i) => {
    if (!ns.has(s.node.key)) ns.set(s.node.key, s.node)
    const prev = steps[i - 1]
    if (prev) {
      const [src, dst] = s.reverse ? [s.node.key, prev.node.key] : [prev.node.key, s.node.key]
      const e: EdgeView = { src, dst, kind: s.via ?? 'path', provenance: 'extracted', confidence: 0, file: '' }
      if (![...es.values()].some((x) => x.src === src && x.dst === dst)) es.set(edgeKey(e), e)
    }
  })
  nodes.value = ns
  edges.value = es
  mode.value = 'nodes'
}

const highlight = computed(() => (path.value?.found ? new Set((path.value.steps ?? []).map((s) => s.node.key)) : null))

async function doSearch() {
  if (!search.q.trim()) return
  const r = await run(() => call(api.GET('/graph/nodes', { params: { query: q({ ...gq.value, q: search.q, semantic: search.semantic || undefined }) } })), panelError)
  if (r) results.value = r.nodes
}

function clearSelection() {
  selected.value = null
  detail.value = null
  community.value = null
  affected.value = null
  path.value = null
}

function onCanvasClick(key: string) {
  if (mode.value === 'whole') {
    select(key)
  } else if (mode.value === 'overview') {
    const id = Number(key.slice(2))
    if (!Number.isNaN(id)) openCommunity(id)
  } else {
    neighbourhood(key, true)
  }
}

// Canvas data.
const maxScore = computed(() => {
  let m = 0
  for (const n of nodes.value.values()) m = Math.max(m, n.hub_score ?? 0)
  return m
})
const maxDegree = computed(() => {
  let m = 1
  for (const n of nodes.value.values()) m = Math.max(m, n.degree)
  return m
})
function nodeSize(n: NodeView) {
  const f = maxScore.value > 0 && n.hub_score !== undefined ? n.hub_score / maxScore.value : n.degree / maxDegree.value
  return 3 + 14 * Math.sqrt(Math.max(0, f))
}

const canvasNodes = computed<CanvasNode[]>(() => {
  if (mode.value === 'whole') {
    const ns = whole.value?.nodes ?? []
    const max = Math.max(1, ...ns.map((n) => n.degree))
    // Sigma's y axis points up; the stored layout's, like SVG's, down.
    return ns.map((n) => ({ key: n.key, label: n.name || n.key, size: 1.5 + 8 * Math.sqrt(n.degree / max), color: communityColor(n.community), kind: n.kind, x: n.x, y: -n.y }))
  }
  if (mode.value === 'overview') {
    const cs = overview.value?.communities ?? []
    const max = Math.max(1, ...cs.map((c) => c.size))
    return cs.map((c) => ({ key: `c:${c.id}`, label: c.label, size: 4 + 20 * Math.sqrt(c.size / max), color: communityColor(c.id), kind: 'community' }))
  }
  return [...nodes.value.values()].map((n) => ({ key: n.key, label: n.name || n.key, size: nodeSize(n), color: communityColor(n.community), kind: n.kind }))
})
const canvasEdges = computed<CanvasEdge[]>(() => {
  if (mode.value === 'whole') {
    const w = whole.value
    if (!w) return []
    return w.edges.map((e) => ({ src: w.nodes[e.s]?.key ?? '', dst: w.nodes[e.t]?.key ?? '', kind: w.kinds[e.k] ?? '', provenance: 'extracted', size: 0.5, color: 'rgba(110,128,138,0.25)' }))
  }
  if (mode.value === 'overview') {
    const ls = overview.value?.links ?? []
    const max = Math.max(1, ...ls.map((l) => l.edges))
    return ls.map((l) => ({ src: `c:${l.src}`, dst: `c:${l.dst}`, kind: 'links', provenance: 'extracted', size: 0.5 + 5 * Math.sqrt(l.edges / max) }))
  }
  return [...edges.value.values()].map((e) => ({ src: e.src, dst: e.dst, kind: e.kind, provenance: e.provenance }))
})

// Filters, over what is drawn.
const nodeKinds = computed(() => [...new Set([...nodes.value.values()].map((n) => n.kind))].sort())
const edgeKinds = computed(() => [...new Set([...edges.value.values()].map((e) => e.kind))].sort())
const provenances = computed(() => [...new Set([...edges.value.values()].map((e) => e.provenance))].sort())
function toggle(set: Set<string>, v: string) {
  if (set.has(v)) set.delete(v)
  else set.add(v)
}
const hideNode = computed(() => {
  const k = new Set(filters.nodeKinds)
  return k.size && mode.value === 'nodes' ? (n: CanvasNode) => k.has(n.kind) : null
})
const hideEdge = computed(() => {
  const k = new Set(filters.edgeKinds)
  const p = new Set(filters.provenance)
  return (k.size || p.size) && mode.value === 'nodes' ? (e: CanvasEdge) => k.has(e.kind) || p.has(e.provenance) : null
})
const visibleNodes = computed(() => [...nodes.value.values()].filter((n) => !filters.nodeKinds.has(n.kind)))
const visibleEdges = computed(() => [...edges.value.values()].filter((e) => !filters.edgeKinds.has(e.kind) && !filters.provenance.has(e.provenance) && !filters.nodeKinds.has(nodes.value.get(e.src)?.kind ?? '') && !filters.nodeKinds.has(nodes.value.get(e.dst)?.kind ?? '')))

const canvasLabel = computed(() =>
  mode.value === 'overview'
    ? `Community overview: ${canvasNodes.value.length} communities. Use the Table tab or the community list for a text view.`
    : mode.value === 'whole'
      ? `Whole graph at its stored layout: ${canvasNodes.value.length} nodes and ${canvasEdges.value.length} edges, coloured by community. Use the Table tab for a text view.`
      : `Graph of ${canvasNodes.value.length} nodes and ${canvasEdges.value.length} edges. Use the Table tab for a text view.`,
)
const wholeCommunities = computed(() => new Map((whole.value?.communities ?? []).map((c) => [c.id, c.label])))
const wholeTop = computed(() => (whole.value?.nodes ?? []).slice(0, 500))

// Start from the URL: a node, a community, or the overview.
watch(
  () => JSON.stringify(g.value),
  async () => {
    nodes.value = new Map()
    edges.value = new Map()
    results.value = null
    whole.value = null
    await loadOverview()
    const node = qs(route.query.node)
    const comm = qs(route.query.community)
    if (node) await neighbourhood(node, false)
    else if (qflag(route.query.whole)) await loadWhole()
    else if (comm && !Number.isNaN(Number(comm))) await openCommunity(Number(comm))
  },
  { immediate: true },
)
const semanticDefault = qflag(route.query.semantic)
search.semantic = semanticDefault
</script>

<template>
  <h1>Explore graph</h1>
  <GraphNav :graph="graphInfo" />
  <GraphPicker />
  <p v-if="!g.scope" class="empty">Choose a scope and repository above, or pick one from <RouterLink to="/graphs">all graphs</RouterLink>.</p>
  <ErrorBanner :error="error" />
  <template v-if="g.scope">
    <form class="filters" role="search" @submit.prevent="doSearch">
      <label for="node-q">Find a node <input id="node-q" v-model="search.q" type="search" placeholder="name, key or path" maxlength="500"></label>
      <label class="check"><input v-model="search.semantic" type="checkbox"> Search by meaning</label>
      <label>Depth <select v-model.number="opts.depth"><option :value="1">1</option><option :value="2">2</option><option :value="3">3</option></select></label>
      <label>Direction <select v-model="opts.direction"><option value="any">Both</option><option value="out">Outgoing</option><option value="in">Incoming</option></select></label>
      <button type="submit">Find</button>
      <button v-if="mode !== 'overview'" type="button" @click="backToCommunities">Back to communities</button>
    </form>
    <form class="filters" @submit.prevent="loadWhole">
      <label>Whole graph, most connected
        <select v-model.number="wholeLimit"><option :value="2000">2,000 nodes</option><option :value="10000">10,000 nodes</option><option :value="50000">50,000 nodes</option><option :value="100000">100,000 nodes</option></select>
      </label>
      <button type="submit">{{ mode === 'whole' ? 'Redraw whole graph' : 'Draw whole graph' }}</button>
    </form>
    <template v-if="mode === 'whole' && whole">
      <p v-if="!whole.nodes.length" class="empty">No layout yet: the graph worker lays a graph out with its communities, shortly after each sync.</p>
      <p v-else-if="whole.truncated" class="hint" role="status">Showing the {{ whole.nodes.length.toLocaleString() }} most connected of {{ whole.total.toLocaleString() }} laid-out nodes, and the edges between them.</p>
    </template>
    <div v-if="results" class="results">
      <h2>Matches</h2>
      <NodeTable :nodes="results" show-similarity>
        <template #actions="{ node }"><button type="button" @click="neighbourhood(node.key, false)">Draw neighbourhood</button></template>
        <template #empty>No nodes matched.</template>
      </NodeTable>
    </div>
    <p v-if="capped" class="flash err" role="status">Only part of the graph is shown: the result hit a size limit (at most {{ MAX_NODES }} nodes are drawn). Narrow the depth or filters to see the rest.</p>

    <div v-if="mode === 'nodes' && (nodeKinds.length || edgeKinds.length)" class="filters graph-filters">
      <fieldset v-if="nodeKinds.length"><legend>Hide node kinds</legend>
        <label v-for="k in nodeKinds" :key="k" class="check"><input type="checkbox" :checked="filters.nodeKinds.has(k)" @change="toggle(filters.nodeKinds, k)"> {{ k }}</label>
      </fieldset>
      <fieldset v-if="edgeKinds.length"><legend>Hide edge kinds</legend>
        <label v-for="k in edgeKinds" :key="k" class="check"><input type="checkbox" :checked="filters.edgeKinds.has(k)" @change="toggle(filters.edgeKinds, k)"> {{ k }}</label>
      </fieldset>
      <fieldset v-if="provenances.length"><legend>Hide provenance</legend>
        <label v-for="k in provenances" :key="k" class="check"><input type="checkbox" :checked="filters.provenance.has(k)" @change="toggle(filters.provenance, k)"> {{ k }}</label>
      </fieldset>
    </div>

    <div class="tabs" role="tablist" aria-label="View">
      <button type="button" role="tab" :aria-selected="view === 'canvas'" @click="view = 'canvas'">Canvas</button>
      <button type="button" role="tab" :aria-selected="view === 'table'" @click="view = 'table'">Table</button>
    </div>
    <Loading :loading="loading" />
    <div class="explore">
      <div class="explore-main">
        <GraphCanvas
          v-if="view === 'canvas'"
          :key="mode === 'whole' ? 'whole' : 'graph'"
          :nodes="canvasNodes"
          :edges="canvasEdges"
          :label="canvasLabel"
          :highlight="highlight"
          :selected="selected"
          :hide-node="hideNode"
          :hide-edge="hideEdge"
          :directed="mode === 'nodes'"
          @click-node="onCanvasClick"
          @click-stage="path = null"
        />
        <template v-else>
          <template v-if="mode === 'whole'">
            <table v-if="wholeTop.length">
              <caption>Most connected nodes<template v-if="whole && whole.nodes.length > wholeTop.length"> ({{ wholeTop.length }} of {{ whole.nodes.length }} drawn)</template></caption>
              <thead><tr><th scope="col">Node</th><th scope="col">Kind</th><th scope="col">File</th><th scope="col">Community</th><th scope="col">Degree</th></tr></thead>
              <tbody><tr v-for="n in wholeTop" :key="n.key"><td><button type="button" class="linkish" @click="select(n.key)">{{ n.name || n.key }}</button></td><td>{{ n.kind }}</td><td><code>{{ n.file }}</code></td><td>{{ n.community === undefined ? '' : (wholeCommunities.get(n.community) ?? n.community) }}</td><td>{{ n.degree }}</td></tr></tbody>
            </table>
          </template>
          <template v-else-if="mode === 'overview'">
            <table v-if="overview?.communities?.length">
              <caption>Communities<template v-if="overview.total"> ({{ overview.communities.length }} of {{ overview.total }})</template></caption>
              <thead><tr><th scope="col">Community</th><th scope="col">Directory</th><th scope="col">Nodes</th><th scope="col">Files</th></tr></thead>
              <tbody><tr v-for="c in overview.communities" :key="c.id"><td><button type="button" class="linkish" @click="openCommunity(c.id)">{{ c.label }}</button></td><td><code>{{ c.directory }}</code></td><td>{{ c.size }}</td><td>{{ c.files }}</td></tr></tbody>
            </table>
            <table v-if="overview?.links?.length">
              <caption>Links between communities</caption>
              <thead><tr><th scope="col">From</th><th scope="col">To</th><th scope="col">Edges</th></tr></thead>
              <tbody><tr v-for="(l, i) in overview.links" :key="i"><td>{{ overview.communities?.find((c) => c.id === l.src)?.label ?? l.src }}</td><td>{{ overview.communities?.find((c) => c.id === l.dst)?.label ?? l.dst }}</td><td>{{ l.edges }}</td></tr></tbody>
            </table>
          </template>
          <template v-else>
            <NodeTable :nodes="visibleNodes" caption="Nodes" show-community>
              <template #actions="{ node }"><button type="button" @click="neighbourhood(node.key, true)">Expand</button></template>
            </NodeTable>
            <table v-if="visibleEdges.length">
              <caption>Edges</caption>
              <thead><tr><th scope="col">From</th><th scope="col">Kind</th><th scope="col">To</th><th scope="col">Provenance</th><th scope="col">Where</th></tr></thead>
              <tbody><tr v-for="e in visibleEdges" :key="edgeKey(e)"><td><NodeLink :node-key="e.src" /></td><td>{{ e.kind }}</td><td><NodeLink :node-key="e.dst" /></td><td>{{ e.provenance }}<template v-if="e.confidence"> ({{ e.confidence }})</template></td><td><code>{{ where(e.file, e.line) }}</code></td></tr></tbody>
            </table>
          </template>
        </template>
      </div>

      <aside class="explore-panel" aria-label="Details">
        <ErrorBanner :error="panelError" />
        <template v-if="detail && selected">
          <h2>{{ detail.node.name || detail.node.key }}</h2>
          <p class="meta"><span class="badge">{{ detail.node.kind }}</span><span><code>{{ where(detail.node.file, detail.node.start_line) }}</code></span><span>degree {{ detail.node.degree }}</span><span v-if="detail.node.community !== undefined">community {{ detail.node.community }}</span></p>
          <p><code class="key">{{ detail.node.key }}</code></p>
          <p v-if="detail.node.signature"><code>{{ detail.node.signature }}</code></p>
          <p v-if="detail.node.summary">{{ detail.node.summary }}</p>
          <p><NodeLink :node-key="detail.node.key" label="Open node page" /></p>
          <div class="button-row">
            <button type="button" @click="neighbourhood(selected, true)">Expand</button>
            <button type="button" @click="loadAffected">What is affected?</button>
          </div>
          <form class="stack" @submit.prevent="findPath">
            <label for="path-to">Path to…</label>
            <input id="path-to" v-model="pathTo" placeholder="node key or name" required>
            <button type="submit">Find path</button>
          </form>
          <template v-if="path">
            <p v-if="!path.found">No path found<template v-if="path.limited"> within the search limit</template>.</p>
            <ol v-else class="path-steps">
              <li v-for="(s, i) in path.steps" :key="i"><template v-if="s.via"><span class="badge">{{ s.reverse ? '←' : '→' }} {{ s.via }}</span> </template><NodeLink :node-key="s.node.key" /></li>
            </ol>
          </template>
          <template v-if="affected">
            <h3>Affected</h3>
            <p>{{ affected.dependents?.length ?? 0 }} dependents in {{ affected.files?.length ?? 0 }} files.<template v-if="affected.capped"> The list hit its limit.</template></p>
            <ul v-if="affected.files?.length"><li v-for="f in affected.files" :key="f.path"><code>{{ f.path }}</code> ({{ f.nodes }})</li></ul>
            <ImpactDetails :tests="affected.tests" :test-runs="affected.test_runs" :tests-capped="affected.tests_capped" :changes-with="affected.changes_with" :groups="affected.groups" :monitors="affected.monitors" :level="3" />
          </template>
          <h3>Neighbours</h3>
          <ul class="neighbours">
            <li v-for="(n, i) in [...(detail.outgoing ?? []), ...(detail.incoming ?? [])]" :key="i">
              <span class="badge">{{ n.direction === 'out' ? '→' : '←' }} {{ n.edge_kind }}</span>
              <button type="button" class="linkish" @click="neighbourhood(n.node.key, true)">{{ n.node.name || n.node.key }}</button>
            </li>
          </ul>
        </template>
        <template v-else-if="community">
          <h2>{{ community.community.label }}</h2>
          <p class="meta"><span><code>{{ community.community.directory }}</code></span><span>{{ community.community.size }} nodes</span><span>{{ community.community.files }} files</span></p>
          <h3>Members</h3>
          <ul class="neighbours">
            <li v-for="n in community.members ?? []" :key="n.key"><button type="button" class="linkish" @click="neighbourhood(n.key, false)">{{ n.name || n.key }}</button> <span class="hint">{{ n.kind }}</span></li>
          </ul>
          <p v-if="community.capped" class="hint">More members than shown.</p>
          <template v-if="community.linked?.length">
            <h3>Linked communities</h3>
            <ul><li v-for="l in community.linked" :key="l.id"><button type="button" class="linkish" @click="openCommunity(l.id)">{{ l.label }}</button> <span class="hint">{{ l.edges }} edges</span></li></ul>
          </template>
        </template>
        <p v-else class="hint">{{ mode === 'overview' ? 'Select a community to list its members, or find a node.' : mode === 'whole' ? 'Select a node to see its details; Expand draws its neighbourhood.' : 'Select a node to see its details. Selecting a node on the canvas also expands its neighbourhood.' }}</p>
      </aside>
    </div>
  </template>
</template>
