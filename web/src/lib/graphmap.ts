// The whole-graph map's geometry, apart from drawing: which communities
// get a colour, fitting the stored layout to a view, and finding the node
// under the pointer.

/** A node as the map needs it (GraphLayoutNode's fields used). */
export interface MapNode {
  x: number;
  y: number;
  degree: number;
  community?: number | undefined;
}

/**
 * The communities drawn in colour: the largest three, in that order. A
 * drawing like this is read all-pairs (any colour beside any other), and
 * only three categorical hues stay apart for every reader; the rest are
 * "Other". The slot follows the community, so it doesn't change with the
 * view.
 */
export const MAP_SLOTS = 3;

export function colourSlots(communities: { id: number }[]): Map<number, number> {
  return new Map(communities.slice(0, MAP_SLOTS).map((c, i) => [c.id, i]));
}

/** A node's radius in screen pixels, at zoom k: by degree, at least 2. */
export function nodeRadius(degree: number, k: number): number {
  const r = 1.2 + Math.sqrt(Math.max(degree, 0)) * 0.45;
  return Math.max(2, Math.min(r * Math.sqrt(k), 14));
}

export interface View {
  k: number; // pixels per layout unit
  tx: number;
  ty: number;
}

/** The view that fits every node into width × height with pad pixels. */
export function fit(nodes: MapNode[], width: number, height: number, pad = 16): View {
  if (!nodes.length || width <= 0 || height <= 0) return { k: 1, tx: width / 2, ty: height / 2 };
  let minX = Infinity,
    minY = Infinity,
    maxX = -Infinity,
    maxY = -Infinity;
  for (const n of nodes) {
    minX = Math.min(minX, n.x);
    maxX = Math.max(maxX, n.x);
    minY = Math.min(minY, n.y);
    maxY = Math.max(maxY, n.y);
  }
  const w = Math.max(maxX - minX, 1e-6);
  const h = Math.max(maxY - minY, 1e-6);
  const k = Math.min((width - 2 * pad) / w, (height - 2 * pad) / h);
  return { k, tx: width / 2 - ((minX + maxX) / 2) * k, ty: height / 2 - ((minY + maxY) / 2) * k };
}

/** The view zoomed by factor about the screen point (sx, sy). */
export function zoomAt(v: View, factor: number, sx: number, sy: number, min = 1e-4, max = 1e4): View {
  const k = Math.min(Math.max(v.k * factor, min), max);
  const f = k / v.k;
  return { k, tx: sx - (sx - v.tx) * f, ty: sy - (sy - v.ty) * f };
}

/**
 * A grid over the nodes' layout positions, for finding the node under a
 * point without testing all of them.
 */
export class HitGrid {
  private cells = new Map<string, number[]>();
  private nodes: MapNode[];
  private size: number;

  constructor(nodes: MapNode[], size: number) {
    this.nodes = nodes;
    this.size = size;
    nodes.forEach((n, i) => {
      const key = this.key(n.x, n.y);
      const c = this.cells.get(key);
      if (c) c.push(i);
      else this.cells.set(key, [i]);
    });
  }

  private key(x: number, y: number): string {
    return `${Math.floor(x / this.size)},${Math.floor(y / this.size)}`;
  }

  /**
   * The index of the nearest node within radius (layout units) of (x, y),
   * or -1. radius must not exceed the grid's cell size.
   */
  nearest(x: number, y: number, radius: number): number {
    const cx = Math.floor(x / this.size);
    const cy = Math.floor(y / this.size);
    let best = -1;
    let bestD = radius * radius;
    for (let dx = -1; dx <= 1; dx++) {
      for (let dy = -1; dy <= 1; dy++) {
        for (const i of this.cells.get(`${cx + dx},${cy + dy}`) ?? []) {
          const n = this.nodes[i]!;
          const d = (n.x - x) ** 2 + (n.y - y) ** 2;
          if (d <= bestD) {
            best = i;
            bestD = d;
          }
        }
      }
    }
    return best;
  }
}
