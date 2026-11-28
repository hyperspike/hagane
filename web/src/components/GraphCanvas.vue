<script setup lang="ts">
// Draws a graph with sigma.js (WebGL). Nodes that come with positions (the
// whole-graph view, laid out on the server) are drawn where they are;
// otherwise layout runs synchronously on the main thread: circular initial
// positions, then ForceAtlas2. No web worker, as the CSP forbids blob:
// workers.
import { onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import Graph from 'graphology'
import Sigma from 'sigma'
import circular from 'graphology-layout/circular'
import forceAtlas2 from 'graphology-layout-forceatlas2'

export interface CanvasNode {
  key: string
  label: string
  size: number
  color: string
  kind: string
  /** A fixed position; when every node has one, no layout runs. */
  x?: number
  y?: number
}
export interface CanvasEdge {
  src: string
  dst: string
  kind: string
  provenance: string
  size?: number
  color?: string
}

const props = defineProps<{
  nodes: CanvasNode[]
  edges: CanvasEdge[]
  label: string
  /** Nodes and edges to emphasize (a path); the rest fades. */
  highlight?: Set<string> | null
  selected?: string | null
  hideNode?: ((n: CanvasNode) => boolean) | null
  hideEdge?: ((e: CanvasEdge) => boolean) | null
  directed?: boolean
}>()
const emit = defineEmits<{ clickNode: [key: string]; clickStage: [] }>()

const container = ref<HTMLDivElement | null>(null)
const graph = new Graph({ multi: true, type: 'directed', allowSelfLoops: false })
const sigma = shallowRef<Sigma | null>(null)
const hovered = ref<string | null>(null)
const failed = ref('')

const colors = { fg: '#172b35', bg: '#ffffff', faded: '#c9d3d8' }
function readColors() {
  if (!container.value) return
  const cs = getComputedStyle(container.value)
  colors.fg = cs.getPropertyValue('--fg').trim() || colors.fg
  colors.bg = cs.getPropertyValue('--card').trim() || colors.bg
  colors.faded = cs.getPropertyValue('--line').trim() || colors.faded
  sigma.value?.setSetting('labelColor', { color: colors.fg })
}

function edgeColor(provenance: string): string {
  return provenance === 'extracted' ? 'rgba(110,128,138,0.85)' : 'rgba(110,128,138,0.35)'
}

function layout(fresh: string[], wasEmpty: boolean) {
  if (graph.order === 0) return
  if (wasEmpty) {
    circular.assign(graph, { scale: 100 })
  } else {
    // Place new nodes beside a neighbour that already has a position.
    for (const k of fresh) {
      let x = (Math.random() - 0.5) * 100
      let y = (Math.random() - 0.5) * 100
      const placed = graph.neighbors(k).find((n) => !fresh.includes(n))
      if (placed) {
        x = (graph.getNodeAttribute(placed, 'x') as number) + (Math.random() - 0.5) * 10
        y = (graph.getNodeAttribute(placed, 'y') as number) + (Math.random() - 0.5) * 10
      }
      graph.mergeNodeAttributes(k, { x, y })
    }
  }
  if (graph.size > 0) {
    forceAtlas2.assign(graph, { iterations: wasEmpty ? 200 : 60, settings: forceAtlas2.inferSettings(graph) })
  }
}

function sync() {
  const wasEmpty = graph.order === 0
  const want = new Set(props.nodes.map((n) => n.key))
  for (const k of graph.nodes()) if (!want.has(k)) graph.dropNode(k)
  const fresh: string[] = []
  const fixed = props.nodes.length > 0 && props.nodes.every((n) => n.x !== undefined && n.y !== undefined)
  for (const n of props.nodes) {
    const attrs: Record<string, unknown> = { label: n.label, size: n.size, color: n.color, kind: n.kind, data: n }
    if (fixed) {
      attrs.x = n.x
      attrs.y = n.y
    }
    if (graph.hasNode(n.key)) graph.mergeNodeAttributes(n.key, attrs)
    else {
      graph.addNode(n.key, { x: 0, y: 0, ...attrs })
      fresh.push(n.key)
    }
  }
  graph.clearEdges()
  for (const e of props.edges) {
    if (e.src === e.dst || !graph.hasNode(e.src) || !graph.hasNode(e.dst)) continue
    graph.addEdge(e.src, e.dst, { size: e.size ?? 1, color: e.color ?? edgeColor(e.provenance), kind: e.kind, data: e })
  }
  if (fresh.length && !fixed) layout(fresh, wasEmpty || fresh.length === graph.order)
  sigma.value?.refresh()
}

function isFaded(key: string): boolean {
  const h = props.highlight
  if (h && h.size) return !h.has(key)
  if (hovered.value) return key !== hovered.value && !graph.areNeighbors(key, hovered.value)
  return false
}

onMounted(() => {
  if (!container.value) return
  try {
    sync()
    sigma.value = new Sigma(graph, container.value, {
      renderEdgeLabels: false,
      defaultEdgeType: props.directed === false ? 'line' : 'arrow',
      labelColor: { color: colors.fg },
      labelRenderedSizeThreshold: 6,
      zIndex: true,
      nodeReducer: (key, attrs) => {
        const n = attrs.data as CanvasNode
        const out: Record<string, unknown> = { ...attrs }
        if (props.hideNode?.(n)) out.hidden = true
        if (isFaded(key)) {
          out.color = colors.faded
          out.label = ''
          out.zIndex = 0
        } else out.zIndex = 1
        if (key === props.selected) {
          out.highlighted = true
          out.zIndex = 2
        }
        return out
      },
      edgeReducer: (key, attrs) => {
        const e = attrs.data as CanvasEdge
        const out: Record<string, unknown> = { ...attrs }
        if (props.hideEdge?.(e)) out.hidden = true
        const [s, d] = graph.extremities(key)
        const h = props.highlight
        if (h && h.size) {
          if (h.has(s) && h.has(d)) {
            out.color = '#d9622b'
            out.size = 2.5
          } else out.hidden = true
        } else if (hovered.value && s !== hovered.value && d !== hovered.value) out.hidden = true
        return out
      },
      defaultDrawNodeHover: (ctx, data, settings) => {
        const size = settings.labelSize
        const label = data.label ?? ''
        ctx.font = `${settings.labelWeight} ${size}px ${settings.labelFont}`
        const w = ctx.measureText(label).width
        ctx.fillStyle = colors.bg
        ctx.fillRect(data.x + data.size + 2, data.y - size / 2 - 4, w + 10, size + 8)
        ctx.fillStyle = colors.fg
        ctx.fillText(label, data.x + data.size + 7, data.y + size / 3)
      },
    })
    readColors()
    const s = sigma.value
    s.on('clickNode', ({ node }) => emit('clickNode', node))
    s.on('clickStage', () => emit('clickStage'))
    s.on('enterNode', ({ node }) => {
      hovered.value = node
      s.refresh({ skipIndexation: true })
    })
    s.on('leaveNode', () => {
      hovered.value = null
      s.refresh({ skipIndexation: true })
    })
  } catch (e) {
    failed.value = e instanceof Error ? e.message : 'The graph could not be drawn.'
  }
  scheme?.addEventListener('change', readColors)
})

const scheme = typeof window.matchMedia === 'function' ? window.matchMedia('(prefers-color-scheme: dark)') : null

onBeforeUnmount(() => {
  scheme?.removeEventListener('change', readColors)
  sigma.value?.kill()
  sigma.value = null
})

watch(() => [props.nodes, props.edges], sync)
watch(
  () => [props.highlight, props.selected, props.hideNode, props.hideEdge],
  () => sigma.value?.refresh({ skipIndexation: true }),
)

function zoom(f: number) {
  const cam = sigma.value?.getCamera()
  if (!cam) return
  if (f > 1) cam.animatedZoom({ duration: 200 })
  else cam.animatedUnzoom({ duration: 200 })
}
function reset() {
  sigma.value?.getCamera().animatedReset({ duration: 200 })
}
function focusNode(key: string) {
  const s = sigma.value
  if (!s || !graph.hasNode(key)) return
  const p = s.getNodeDisplayData(key)
  if (p) s.getCamera().animate({ x: p.x, y: p.y, ratio: 0.5 }, { duration: 300 })
}
defineExpose({ focusNode })
</script>

<template>
  <div class="canvas-wrap">
    <div class="canvas-tools" role="toolbar" aria-label="Canvas view">
      <button type="button" @click="zoom(2)">Zoom in</button>
      <button type="button" @click="zoom(0.5)">Zoom out</button>
      <button type="button" @click="reset">Reset view</button>
    </div>
    <p v-if="failed" class="flash err" role="alert">The graph could not be drawn ({{ failed }}). The Table tab lists the same nodes and edges.</p>
    <div ref="container" class="graph-canvas" role="img" :aria-label="label"></div>
  </div>
</template>
