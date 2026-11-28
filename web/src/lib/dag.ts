// A layered drawing of a directed graph (docs/decisions/decision-record-graph.md):
// an edge from → to puts `to` in a layer above `from`, so the records
// others build on sit at the top. Cycles are broken by reversing the edges
// a depth-first search finds going back (they are drawn, marked `back`),
// layers are longest paths, and each layer is ordered by the barycenter of
// its neighbours to cut crossings. Nodes with no edges are left out of the
// layers and returned in `isolated`.

export interface DagEdge {
  from: string
  to: string
}

export interface PlacedNode {
  id: string
  layer: number
  x: number
  y: number
}

export interface PlacedEdge<E extends DagEdge = DagEdge> {
  edge: E
  // back is an edge that went against the layering (part of a cycle).
  back: boolean
  x1: number
  y1: number
  x2: number
  y2: number
}

export interface DagLayout<E extends DagEdge = DagEdge> {
  nodes: PlacedNode[]
  edges: PlacedEdge<E>[]
  isolated: string[]
  width: number
  height: number
  layers: number
}

export interface DagOptions {
  nodeWidth: number
  nodeHeight: number
  gapX: number
  gapY: number
  sweeps?: number
}

export function layoutDag<E extends DagEdge>(ids: string[], edges: E[], o: DagOptions): DagLayout<E> {
  const known = new Set(ids)
  const usable = edges.filter((e) => e.from !== e.to && known.has(e.from) && known.has(e.to))
  const linked = new Set<string>()
  for (const e of usable) {
    linked.add(e.from)
    linked.add(e.to)
  }
  const order = [...ids].sort()
  const isolated = order.filter((id) => !linked.has(id))
  const nodes = order.filter((id) => linked.has(id))

  // Break cycles: edges a DFS meets going back to a node on its stack.
  const out = new Map<string, string[]>()
  for (const id of nodes) out.set(id, [])
  for (const e of usable) out.get(e.from)!.push(e.to)
  for (const l of out.values()) l.sort()
  const state = new Map<string, 0 | 1 | 2>()
  const backPairs = new Set<string>()
  const pair = (a: string, b: string) => a + '\u0000' + b
  for (const root of nodes) {
    if (state.get(root)) continue
    // Iterative DFS, so a long chain cannot overflow the stack.
    const stack: [string, number][] = [[root, 0]]
    state.set(root, 1)
    for (let top = stack.at(-1); top; top = stack.at(-1)) {
      const next = out.get(top[0])!
      if (top[1] >= next.length) {
        state.set(top[0], 2)
        stack.pop()
        continue
      }
      const n = next[top[1]++]!
      const s = state.get(n) ?? 0
      if (s === 1) backPairs.add(pair(top[0], n))
      else if (s === 0) {
        state.set(n, 1)
        stack.push([n, 0])
      }
    }
  }
  const isBack = (e: DagEdge) => backPairs.has(pair(e.from, e.to))

  // Layers: a node sits one below the lowest node it points at, walking
  // the forward edges only (an acyclic graph now).
  const fwd = new Map<string, string[]>()
  for (const id of nodes) fwd.set(id, [])
  for (const e of usable) if (!isBack(e)) fwd.get(e.from)!.push(e.to)
  const layer = new Map<string, number>()
  const visit = (root: string) => {
    const stack: [string, number][] = [[root, 0]]
    for (let top = stack.at(-1); top; top = stack.at(-1)) {
      const next = fwd.get(top[0])!
      if (top[1] < next.length) {
        const n = next[top[1]++]!
        if (!layer.has(n)) stack.push([n, 0])
        continue
      }
      let l = 0
      for (const n of next) l = Math.max(l, (layer.get(n) ?? 0) + 1)
      layer.set(top[0], l)
      stack.pop()
    }
  }
  for (const id of nodes) if (!layer.has(id)) visit(id)

  const layers: string[][] = []
  for (const id of nodes) {
    const l = layer.get(id)!
    ;(layers[l] ??= []).push(id)
  }
  for (let i = 0; i < layers.length; i++) layers[i] ??= []

  // Barycenter ordering, sweeping down then up.
  const nbrs = new Map<string, string[]>()
  for (const id of nodes) nbrs.set(id, [])
  for (const e of usable) {
    nbrs.get(e.from)!.push(e.to)
    nbrs.get(e.to)!.push(e.from)
  }
  const pos = new Map<string, number>()
  const index = () => layers.forEach((ls) => ls.forEach((id, i) => pos.set(id, i / Math.max(ls.length - 1, 1))))
  index()
  const sweeps = o.sweeps ?? 8
  for (let s = 0; s < sweeps; s++) {
    const range = s % 2 === 0 ? layers.map((_, i) => i) : layers.map((_, i) => layers.length - 1 - i)
    for (const i of range) {
      const bary = new Map<string, number>()
      const ls = layers[i]!
      for (const id of ls) {
        const ps = nbrs.get(id)!.map((n) => pos.get(n)!).filter((v) => v !== undefined)
        bary.set(id, ps.length ? ps.reduce((a, b) => a + b, 0) / ps.length : pos.get(id)!)
      }
      ls.sort((a, b) => bary.get(a)! - bary.get(b)! || (a < b ? -1 : 1))
      ls.forEach((id, j) => pos.set(id, j / Math.max(ls.length - 1, 1)))
    }
  }

  const widest = Math.max(1, ...layers.map((l) => l.length))
  const width = widest * o.nodeWidth + (widest - 1) * o.gapX
  const placed = new Map<string, PlacedNode>()
  layers.forEach((ls, l) => {
    const row = ls.length * o.nodeWidth + (ls.length - 1) * o.gapX
    const left = (width - row) / 2
    ls.forEach((id, j) => {
      placed.set(id, { id, layer: l, x: left + j * (o.nodeWidth + o.gapX), y: l * (o.nodeHeight + o.gapY) })
    })
  })
  const placedEdges: PlacedEdge<E>[] = usable.map((e) => {
    const a = placed.get(e.from)!
    const b = placed.get(e.to)!
    const back = isBack(e)
    // From the bottom of the upper node to the top of the lower one.
    const [up, down] = a.y >= b.y ? [b, a] : [a, b]
    const sameRow = a.y === b.y
    return {
      edge: e,
      back,
      x1: a.x + o.nodeWidth / 2,
      y1: sameRow ? a.y + o.nodeHeight / 2 : a === down ? a.y : a.y + o.nodeHeight,
      x2: b.x + o.nodeWidth / 2,
      y2: sameRow ? b.y + o.nodeHeight / 2 : b === up ? b.y + o.nodeHeight : b.y,
    }
  })
  return {
    nodes: [...placed.values()],
    edges: placedEdges,
    isolated,
    width,
    height: layers.length ? layers.length * o.nodeHeight + (layers.length - 1) * o.gapY : 0,
    layers: layers.length,
  }
}
