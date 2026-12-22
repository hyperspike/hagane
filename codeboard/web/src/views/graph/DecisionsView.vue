<script setup lang="ts">
// The repository's decision records as a DAG (docs/decisions/decision-record-graph.md):
// each record sits below the records it cites, so foundations are at the
// top. Click a record to see what it builds on and what builds on it.
import { computed, ref } from 'vue'
import { api, call } from '@/api/client'
import type { DecisionLink, DecisionRecord } from '@/api/types'
import { useAsync } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { useGraphRef, graphQuery, graphLinkQuery } from '@/lib/graph'
import { layoutDag } from '@/lib/dag'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import GraphNav from '@/components/GraphNav.vue'
import GraphPicker from '@/components/GraphPicker.vue'
import TrustBadge from '@/components/TrustBadge.vue'

const g = useGraphRef()
const { data, error, loading } = useAsync(
  () => call(api.GET('/graph/decisions', { params: { query: graphQuery(g.value) } })),
  () => JSON.stringify(g.value),
)
useTitle(() => (data.value ? `Decisions · ${data.value.graph.repo}@${data.value.graph.ref}` : 'Decisions'))

// Inferred links are bare file names in the text (`client.md`); extracted
// ones are Markdown links.
const inferred = ref(true)
const showSuperseded = ref(true)
const selected = ref<string | null>(null)
const hovered = ref<string | null>(null)

const W = 200
const H = 46
const retired = new Set(['superseded', 'deprecated', 'rejected'])

// Clicking a legend key picks a status: its records are listed below the
// graph and highlighted in it, or, with onlyStatus, the graph shows only them.
type Bucket = 'accepted' | 'proposed' | 'retired' | 'none'
const statusFilter = ref<Bucket | null>(null)
const onlyStatus = ref(false)
const buckets: Bucket[] = ['accepted', 'proposed', 'retired', 'none']
const bucketLabel: Record<Bucket, string> = { accepted: 'Accepted', proposed: 'Proposed', retired: 'Superseded', none: 'No status' }

const base = computed(() => {
  const rs = data.value?.decisions.records ?? []
  return showSuperseded.value ? rs : rs.filter((r) => !retired.has(r.status) && r.memory_status !== 'superseded')
})
const matches = (r: DecisionRecord) => !statusFilter.value || bucket(r) === statusFilter.value
const records = computed(() => (statusFilter.value && onlyStatus.value ? base.value.filter(matches) : base.value))
const byPath = computed(() => new Map(records.value.map((r) => [r.path, r])))
const links = computed(() =>
  (data.value?.decisions.links ?? []).filter(
    (l) => byPath.value.has(l.from) && byPath.value.has(l.to) && (inferred.value || l.confidence >= 100 || l.kind === 'superseded_by'),
  ),
)
const layout = computed(() => layoutDag(records.value.map((r) => r.path), links.value, { nodeWidth: W, nodeHeight: H, gapX: 24, gapY: 70 }))
const PAD = 16
const svgW = computed(() => layout.value.width + 2 * PAD)
const svgH = computed(() => layout.value.height + 2 * PAD)

const focus = computed(() => hovered.value ?? selected.value)
const near = computed(() => {
  const f = focus.value
  if (!f) return null
  const s = new Set([f])
  for (const l of links.value) {
    if (l.from === f) s.add(l.to)
    if (l.to === f) s.add(l.from)
  }
  return s
})
const touches = (l: DecisionLink) => !focus.value || l.from === focus.value || l.to === focus.value
const edgeFaint = (l: DecisionLink) => {
  if (focus.value) return !touches(l)
  return !!statusFilter.value && !(matches(byPath.value.get(l.from)!) && matches(byPath.value.get(l.to)!))
}
const nodeFaint = (id: string) => (near.value ? !near.value.has(id) : !matches(byPath.value.get(id)!))

const sel = computed(() => (selected.value ? byPath.value.get(selected.value) : undefined))
const buildsOn = computed(() => links.value.filter((l) => l.from === selected.value).map((l) => ({ l, r: byPath.value.get(l.to)! })))
const builtOnBy = computed(() => links.value.filter((l) => l.to === selected.value).map((l) => ({ l, r: byPath.value.get(l.from)! })))

function short(t: string, n = 28) {
  return t.length > n ? t.slice(0, n - 1) + '…' : t
}
function bucket(r: DecisionRecord): Bucket {
  const c = statusClass(r)
  return c === 'accepted' || c === 'proposed' || c === 'retired' ? c : 'none'
}
function statusClass(r: DecisionRecord) {
  if (r.memory_status === 'superseded' || retired.has(r.status)) return 'retired'
  return r.status || 'none'
}
function edgePath(e: { x1: number; y1: number; x2: number; y2: number }) {
  const dy = Math.max(30, Math.abs(e.y2 - e.y1) / 2)
  const up = e.y2 < e.y1 ? -1 : 1
  return `M${e.x1 + PAD},${e.y1 + PAD} C${e.x1 + PAD},${e.y1 + PAD + up * dy} ${e.x2 + PAD},${e.y2 + PAD - up * dy} ${e.x2 + PAD},${e.y2 + PAD}`
}
function toggle(path: string) {
  selected.value = selected.value === path ? null : path
}
const nodeQuery = (path: string) => graphLinkQuery(g.value, { node: path })
const counts = computed(() => {
  const c: Record<Bucket, number> = { accepted: 0, proposed: 0, retired: 0, none: 0 }
  for (const r of base.value) c[bucket(r)]++
  return c
})
const filtered = computed(() =>
  statusFilter.value ? base.value.filter(matches).sort((a, b) => a.title.localeCompare(b.title)) : [],
)
function pickStatus(b: Bucket) {
  statusFilter.value = statusFilter.value === b ? null : b
}
function showRecord(path: string) {
  selected.value = path
  document.getElementById(`dag-${path}`)?.scrollIntoView({ block: 'center', inline: 'center', behavior: 'smooth' })
}
</script>

<template>
  <h1>Decision records</h1>
  <GraphNav :graph="data?.graph" />
  <GraphPicker />
  <p v-if="!g.scope" class="empty">Choose a scope and repository above, or pick one from <RouterLink to="/graphs">all graphs</RouterLink>.</p>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <p class="hint">
      Records under <code>docs/decisions/</code> and <code>docs/adr/</code>, and any imported as memories. Each record sits below the
      records it cites, so the ones others build on are at the top. Dashed arrows close a cycle; orange arrows mark a supersession.
    </p>
    <p v-if="!data.decisions.records.length" class="empty">This graph has no decision records.</p>
    <template v-else>
      <div class="dag-controls">
        <label><input v-model="inferred" type="checkbox" /> Include links inferred from bare file names</label>
        <label><input v-model="showSuperseded" type="checkbox" /> Show superseded records</label>
        <span class="dag-legend" role="group" aria-label="Filter by status">
          <button
            v-for="b in buckets"
            :key="b"
            type="button"
            :class="['dag-key', b, { active: statusFilter === b }]"
            :aria-pressed="statusFilter === b"
            :disabled="!counts[b] && statusFilter !== b"
            :title="statusFilter === b ? 'Clear the status filter' : `List and highlight ${bucketLabel[b].toLowerCase()} records`"
            @click="pickStatus(b)"
          >
            {{ bucketLabel[b].toLowerCase() }} {{ counts[b] }}
          </button>
        </span>
        <label v-if="statusFilter"><input v-model="onlyStatus" type="checkbox" /> Only {{ bucketLabel[statusFilter].toLowerCase() }} records in the graph</label>
      </div>
      <p v-if="data.decisions.truncated" class="badge warn">Only the first records are shown.</p>
      <div v-if="layout.nodes.length" class="dag-scroll">
        <svg
          :width="svgW"
          :height="svgH"
          :viewBox="`0 0 ${svgW} ${svgH}`"
          role="img"
          :aria-label="`${layout.nodes.length} linked decision records in ${layout.layers} layers`"
        >
          <defs>
            <marker id="dag-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">
              <path d="M0,0 L10,5 L0,10 z" class="dag-arrowhead" />
            </marker>
          </defs>
          <g>
            <path
              v-for="(e, i) in layout.edges"
              :key="i"
              :d="edgePath(e)"
              :class="['dag-edge', e.edge.kind, { back: e.back, faint: edgeFaint(e.edge), weak: e.edge.confidence < 100 }]"
              marker-end="url(#dag-arrow)"
            />
          </g>
          <g
            v-for="n in layout.nodes"
            :id="`dag-${n.id}`"
            :key="n.id"
            :transform="`translate(${n.x + PAD},${n.y + PAD})`"
            :class="['dag-node', statusClass(byPath.get(n.id)!), { faint: nodeFaint(n.id), chosen: selected === n.id }]"
            tabindex="0"
            role="button"
            :aria-pressed="selected === n.id"
            @click="toggle(n.id)"
            @keydown.enter.prevent="toggle(n.id)"
            @keydown.space.prevent="toggle(n.id)"
            @mouseenter="hovered = n.id"
            @mouseleave="hovered = null"
            @focus="hovered = n.id"
            @blur="hovered = null"
          >
            <title>{{ byPath.get(n.id)!.title }} ({{ n.id }})</title>
            <rect :width="W" :height="H" rx="6" />
            <rect class="dag-stripe" width="5" :height="H" rx="2" />
            <text x="12" y="19">{{ short(byPath.get(n.id)!.title) }}</text>
            <text x="12" y="36" class="dag-path">{{ short(n.id.split('/').pop()!, 32) }}</text>
          </g>
        </svg>
      </div>

      <section v-if="statusFilter" class="dag-filtered">
        <h2>
          {{ bucketLabel[statusFilter] }} records ({{ filtered.length }})
          <button type="button" class="link" @click="statusFilter = null">clear</button>
        </h2>
        <ul v-if="filtered.length" class="dag-isolated">
          <li v-for="r in filtered" :key="r.path">
            <a href="#" :aria-current="selected === r.path" @click.prevent="showRecord(r.path)">{{ r.title }}</a>
            <span class="hint"> · <RouterLink :to="{ path: '/graph/node', query: nodeQuery(r.path) }"><code>{{ r.path.split('/').pop() }}</code></RouterLink></span>
            <span v-if="statusFilter === 'none' && r.status" class="hint"> ({{ r.status }})</span>
          </li>
        </ul>
        <p v-else class="empty">None.</p>
      </section>

      <section v-if="sel" class="dag-detail" aria-live="polite">
        <h2>{{ sel.title }}</h2>
        <p class="meta">
          <RouterLink :to="{ path: '/graph/node', query: nodeQuery(sel.path) }"><code>{{ sel.path }}</code></RouterLink>
          <span v-if="sel.memory_id">
            · imported as <RouterLink :to="`/memories/${sel.memory_id}`">a memory</RouterLink>
            <TrustBadge v-if="sel.trust" :trust="sel.trust" />
            <span v-if="sel.memory_status === 'superseded'" class="badge">superseded</span>
          </span>
          <span v-else> · not imported</span>
        </p>
        <p v-if="sel.status_text">{{ sel.status_text }}</p>
        <div class="two">
          <div>
            <h3>Builds on</h3>
            <ul v-if="buildsOn.length">
              <li v-for="{ l, r } in buildsOn" :key="r.path">
                <a href="#" @click.prevent="selected = r.path">{{ r.title }}</a>
                <span v-if="l.kind === 'superseded_by'" class="badge warn">superseded by</span>
                <span v-else-if="l.confidence < 100" class="hint"> (name only)</span>
              </li>
            </ul>
            <p v-else class="empty">Nothing.</p>
          </div>
          <div>
            <h3>Built on by</h3>
            <ul v-if="builtOnBy.length">
              <li v-for="{ l, r } in builtOnBy" :key="r.path">
                <a href="#" @click.prevent="selected = r.path">{{ r.title }}</a>
                <span v-if="l.kind === 'superseded_by'" class="badge warn">supersedes it</span>
                <span v-else-if="l.confidence < 100" class="hint"> (name only)</span>
              </li>
            </ul>
            <p v-else class="empty">Nothing.</p>
          </div>
        </div>
      </section>

      <template v-if="layout.isolated.length">
        <h2>Unlinked records</h2>
        <p class="hint">These cite no other record, and none cites them.</p>
        <ul class="dag-isolated">
          <li v-for="p in layout.isolated" :key="p">
            <RouterLink :to="{ path: '/graph/node', query: nodeQuery(p) }">{{ byPath.get(p)!.title }}</RouterLink>
            <span :class="['dag-key', statusClass(byPath.get(p)!)]">{{ byPath.get(p)!.status || 'no status' }}</span>
          </li>
        </ul>
      </template>
    </template>
  </template>
</template>

<style scoped>
.dag-controls {
  display: flex;
  flex-wrap: wrap;
  gap: 0.5rem 1.25rem;
  align-items: center;
  margin: 0.5rem 0;
}
.dag-legend {
  display: flex;
  gap: 0.5rem;
  flex-wrap: wrap;
}
.dag-key {
  font-size: 0.85em;
  padding: 0.05rem 0.45rem;
  border-radius: 999px;
  border: 1px solid var(--line);
}
.dag-key.accepted { background: var(--okbg); color: var(--ok); }
.dag-key.proposed { background: var(--warnbg); color: var(--warn); }
.dag-key.retired { color: var(--muted); text-decoration: line-through; }
button.dag-key { font: inherit; font-size: 0.85em; min-height: 0; padding: 0.05rem 0.45rem; cursor: pointer; }
button.dag-key:disabled { cursor: default; opacity: 0.5; }
button.dag-key.none { background: var(--card); color: var(--fg); }
button.dag-key.active { outline: 2px solid var(--accent); outline-offset: 1px; }
.dag-filtered { margin-top: 1rem; }
.dag-filtered h2 button.link { font-size: 0.6em; font-weight: normal; margin-left: 0.5rem; color: var(--accent); }
.dag-filtered a[aria-current='true'] { font-weight: 600; }
.dag-scroll {
  overflow: auto;
  max-height: 75vh;
  border: 1px solid var(--line);
  border-radius: 6px;
  background: var(--bg);
}
svg { display: block; }
.dag-node { cursor: pointer; outline: none; }
.dag-node rect { fill: var(--card); stroke: var(--line); }
.dag-node .dag-stripe { stroke: none; fill: var(--muted); }
.dag-node.accepted .dag-stripe { fill: var(--ok); }
.dag-node.proposed .dag-stripe { fill: var(--warn); }
.dag-node.retired text { fill: var(--muted); text-decoration: line-through; }
.dag-node text { fill: var(--fg); font-size: 12px; }
.dag-node .dag-path { fill: var(--muted); font-size: 10.5px; font-family: ui-monospace, monospace; }
.dag-node:hover rect:first-of-type,
.dag-node:focus-visible rect:first-of-type,
.dag-node.chosen rect:first-of-type { stroke: var(--accent); stroke-width: 2; }
.dag-node.faint { opacity: 0.3; }
.dag-edge { fill: none; stroke: var(--muted); stroke-width: 1.2; opacity: 0.75; }
.dag-edge.weak { stroke-width: 0.8; }
.dag-edge.back { stroke-dasharray: 4 3; }
.dag-edge.superseded_by { stroke: var(--warn); stroke-width: 2; }
.dag-edge.faint { opacity: 0.08; }
.dag-arrowhead { fill: var(--muted); }
.dag-detail { margin-top: 1rem; }
.dag-isolated { columns: 2 18rem; }
.dag-isolated li { break-inside: avoid; }
</style>
