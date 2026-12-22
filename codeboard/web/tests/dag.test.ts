import { describe, expect, it } from 'vitest'
import { layoutDag } from '@/lib/dag'

const o = { nodeWidth: 100, nodeHeight: 40, gapX: 20, gapY: 60 }

describe('layoutDag', () => {
  it('puts what is cited above what cites it', () => {
    const l = layoutDag(['a', 'b', 'c'], [{ from: 'a', to: 'b' }, { from: 'b', to: 'c' }, { from: 'a', to: 'c' }], o)
    const layer = Object.fromEntries(l.nodes.map((n) => [n.id, n.layer]))
    expect(layer).toEqual({ c: 0, b: 1, a: 2 })
    expect(l.layers).toBe(3)
    expect(l.edges.every((e) => !e.back)).toBe(true)
    // Arrows run from the top of the citing node to the bottom of the cited one.
    const ab = l.edges.find((e) => e.edge.from === 'a' && e.edge.to === 'b')!
    expect(ab.y1).toBe(2 * 100)
    expect(ab.y2).toBe(100 + 40)
  })

  it('breaks cycles and marks the reversed edge', () => {
    const l = layoutDag(['a', 'b', 'c'], [{ from: 'a', to: 'b' }, { from: 'b', to: 'c' }, { from: 'c', to: 'a' }], o)
    expect(l.edges.filter((e) => e.back)).toHaveLength(1)
    expect(new Set(l.nodes.map((n) => n.layer)).size).toBe(3)
  })

  it('leaves unlinked nodes out of the layers', () => {
    const l = layoutDag(['a', 'b', 'lone', 'gone'], [{ from: 'a', to: 'b' }, { from: 'a', to: 'missing' }, { from: 'a', to: 'a' }], o)
    expect(l.isolated).toEqual(['gone', 'lone'])
    expect(l.nodes.map((n) => n.id).sort()).toEqual(['a', 'b'])
    expect(l.edges).toHaveLength(1)
  })

  it('orders a layer to avoid crossings', () => {
    // x1 cites p1 and x2 cites p2; both pairs should stay on the same side.
    const l = layoutDag(['p1', 'p2', 'x1', 'x2'], [{ from: 'x2', to: 'p2' }, { from: 'x1', to: 'p1' }, { from: 'x1', to: 'p1' }], o)
    const x = Object.fromEntries(l.nodes.map((n) => [n.id, n.x]))
    expect(Math.sign(x.p1! - x.p2!)).toBe(Math.sign(x.x1! - x.x2!))
  })

  it('survives a long chain', () => {
    const ids = Array.from({ length: 5000 }, (_, i) => `n${String(i).padStart(5, '0')}`)
    const edges = ids.slice(1).map((id, i) => ({ from: id, to: ids[i]! }))
    const l = layoutDag(ids, edges, { ...o, sweeps: 1 })
    expect(l.layers).toBe(5000)
  })
})
