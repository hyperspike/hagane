package codegraph

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Graph layout (docs/decisions/code-graph-layout.md). The graph worker lays
// out every graph after detecting its communities, and stores a position
// per node, so the portal's whole-graph view and the SVG and canvas exports
// draw graphs of any size without laying them out per request.
//
// The layout has two levels, both deterministic:
//
//  1. Each community is laid out on its own by force-directed placement
//     (Fruchterman-Reingold) over its internal structural edges, with
//     repulsion approximated by Barnes-Hut, so an iteration costs
//     O(n log n + edges) rather than O(n²). Repulsion over the whole range
//     matters: cut off at a short distance, it cannot hold a community
//     open against its long edges, and the layout collapses.
//  2. The communities, as discs sized by their layouts, are placed largest
//     first, each at the free spot nearest the weighted centre of the
//     already-placed communities it has edges to. Discs never overlap, so a
//     community reads as one cluster.
//
// The unit is the ideal edge length. Nodes outside every community (no
// structural edges, or dependency nodes) get no position.

const (
	// layoutGap is the space left between two communities' discs.
	layoutGap = 2.0
	// layoutRound rounds stored coordinates, so an unchanged graph writes
	// nothing.
	layoutRound = 100.0
)

// Whole-graph view limits: nodes are the most connected first.
const (
	DefaultLayoutNodes = 10_000
	MaxLayoutNodes     = 100_000
	// layoutEdgesPerNode bounds the edges of a view relative to its nodes.
	layoutEdgesPerNode = 6
	// layoutCommunities is how many community labels a view carries.
	layoutCommunities = 500
)

// LayoutNode is a node of the whole-graph view, at its stored position.
type LayoutNode struct {
	Key       string   `json:"key"`
	Kind      string   `json:"kind"`
	Name      string   `json:"name"`
	File      string   `json:"file"`
	Community *int     `json:"community,omitempty"`
	Degree    int      `json:"degree"`
	HubScore  *float32 `json:"hub_score,omitempty"`
	X         float32  `json:"x"`
	Y         float32  `json:"y"`
}

// LayoutEdge is an edge of the whole-graph view between two indexes of
// Layout.Nodes; K indexes Layout.Kinds.
type LayoutEdge struct {
	S int `json:"s"`
	T int `json:"t"`
	K int `json:"k"`
}

// Layout is a graph drawn whole at its stored positions: the most
// connected laid-out nodes up to a limit, the structural edges between
// them, and the largest communities' labels.
type Layout struct {
	Nodes       []LayoutNode `json:"nodes"`
	Edges       []LayoutEdge `json:"edges"`
	Kinds       []string     `json:"kinds"`
	Communities []Community  `json:"communities"`
	// Total is how many nodes of the graph have a position.
	Total int64 `json:"total"`
	// Truncated is set when nodes or edges were left out at the limits.
	Truncated bool `json:"truncated,omitempty"`
}

// Layout returns the whole-graph view with up to limit nodes
// (DefaultLayoutNodes when zero, at most MaxLayoutNodes). It is empty until
// the graph worker has laid the graph out (Graph.AnalyticsPending).
func (s *Service) Layout(ctx context.Context, p access.Caller, ref GraphRef, limit int) (Graph, Layout, error) {
	limit = clamp(limit, DefaultLayoutNodes, MaxLayoutNodes)
	out := Layout{Nodes: []LayoutNode{}, Edges: []LayoutEdge{}, Kinds: []string{}, Communities: []Community{}}
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		rows, err := q.CodeLayoutNodes(ctx, db.CodeLayoutNodesParams{GraphID: g.ID, MaxRows: maxRows(limit)})
		if err != nil || len(rows) == 0 {
			return err
		}
		if out.Total, err = q.CodeLayoutNodeCount(ctx, g.ID); err != nil {
			return err
		}
		out.Truncated = out.Total > int64(len(rows))
		ids := make([]uuid.UUID, len(rows))
		index := make(map[uuid.UUID]int, len(rows))
		for i, r := range rows {
			ids[i], index[r.ID] = r.ID, i
			n := LayoutNode{Key: r.Key, Kind: r.Kind, Name: r.Name, File: r.FilePath, Degree: int(r.Degree),
				HubScore: r.HubScore, X: r.X, Y: r.Y}
			if r.Community != nil {
				c := int(*r.Community)
				n.Community = &c
			}
			out.Nodes = append(out.Nodes, n)
		}
		maxEdges := len(rows) * layoutEdgesPerNode
		edges, err := q.CodeLayoutEdges(ctx, db.CodeLayoutEdgesParams{Ids: ids, GraphID: g.ID, MaxRows: maxRows(maxEdges + 1)})
		if err != nil {
			return err
		}
		if len(edges) > maxEdges {
			edges, out.Truncated = edges[:maxEdges], true
		}
		kinds := map[string]int{}
		for _, e := range edges {
			k, ok := kinds[e.Kind]
			if !ok {
				k = len(out.Kinds)
				kinds[e.Kind] = k
				out.Kinds = append(out.Kinds, e.Kind)
			}
			out.Edges = append(out.Edges, LayoutEdge{S: index[e.Src], T: index[e.Dst], K: k})
		}
		cs, err := communitySummaries(ctx, q, g.ID, nil, layoutCommunities)
		if err != nil {
			return err
		}
		if cs != nil {
			out.Communities = cs
		}
		return nil
	})
	return g, out, err
}

// layoutEdge is an undirected, weighted edge between two node indexes.
type layoutEdge struct {
	a, b int32
	w    float64
}

// refreshLayout lays out a graph from the communities refreshCommunities
// just assigned and the same structural edges, and stores it as the
// graph's one layout row when it changed. It returns how many positions it
// wrote: 0 for an unchanged layout.
func refreshLayout(ctx context.Context, q *db.Queries, graph uuid.UUID, s structure) (int64, error) {
	pos := computeLayout(s.communities, s.src, s.dst, s.weight)
	ids := make([]uuid.UUID, 0, len(pos))
	xs := make([]float32, 0, len(pos))
	ys := make([]float32, 0, len(pos))
	for i, p := range pos {
		if !p.ok {
			continue
		}
		ids = append(ids, s.ids[i])
		xs = append(xs, float32(math.Round(p.x*layoutRound)/layoutRound))
		ys = append(ys, float32(math.Round(p.y*layoutRound)/layoutRound))
	}
	n, err := q.UpsertCodeGraphLayout(ctx, db.UpsertCodeGraphLayoutParams{NodeIds: ids, Xs: xs, Ys: ys, GraphID: graph})
	if err != nil {
		return 0, fmt.Errorf("store layout: %w", err)
	}
	if n == 0 {
		return 0, nil
	}
	return int64(len(ids)), nil
}

// positions reads a graph's stored layout, by node id.
func positions(ctx context.Context, q *db.Queries, graph uuid.UUID) (map[uuid.UUID]Position, error) {
	rows, err := q.CodeGraphLayout(ctx, graph)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	r := rows[0]
	out := make(map[uuid.UUID]Position, len(r.NodeIds))
	for i, id := range r.NodeIds {
		if i < len(r.Xs) && i < len(r.Ys) {
			out[id] = Position{X: r.Xs[i], Y: r.Ys[i]}
		}
	}
	return out, nil
}

// point is a laid-out position; ok is false for a node without one.
type point struct {
	x, y float64
	ok   bool
}

// computeLayout positions every node whose community is not -1. community
// has one entry per node; src, dst and w are the structural edges between
// node indexes (any direction, duplicates allowed).
func computeLayout(community []int32, src, dst []int32, w []float64) []point {
	out := make([]point, len(community))
	// Group the nodes by community, in node order.
	members := map[int32][]int32{}
	for i, c := range community {
		if c >= 0 {
			members[c] = append(members[c], int32(i))
		}
	}
	if len(members) == 0 {
		return out
	}
	ids := make([]int32, 0, len(members))
	for c := range members {
		ids = append(ids, c)
	}
	slices.Sort(ids)
	// Split the edges into each community's internal edges and the edge
	// weight between pairs of communities.
	local := make([]int32, len(community)) // node -> index in its community
	for _, c := range ids {
		for j, n := range members[c] {
			local[n] = int32(j)
		}
	}
	internal := map[int32][]layoutEdge{}
	between := map[[2]int32]float64{}
	for i := range src {
		a, b := src[i], dst[i]
		if a == b || a < 0 || b < 0 || int(a) >= len(community) || int(b) >= len(community) {
			continue
		}
		ca, cb := community[a], community[b]
		if ca < 0 || cb < 0 {
			continue
		}
		if ca == cb {
			internal[ca] = append(internal[ca], layoutEdge{local[a], local[b], w[i]})
			continue
		}
		if ca > cb {
			ca, cb = cb, ca
		}
		between[[2]int32{ca, cb}] += w[i]
	}
	// Level 1: each community on its own, centred on the origin.
	type disc struct {
		id     int32
		r      float64
		cx, cy float64
		pts    []point
	}
	discs := make([]*disc, len(ids))
	byID := make(map[int32]int, len(ids))
	for i, c := range ids {
		pts := forceLayout(len(members[c]), internal[c])
		r := 0.5
		for _, p := range pts {
			r = max(r, math.Hypot(p.x, p.y)+0.5)
		}
		discs[i] = &disc{id: c, r: r, pts: pts}
		byID[c] = i
	}
	// Level 2: place the discs, largest first (then by community number).
	order := make([]int, len(discs))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		if c := cmp.Compare(discs[b].r, discs[a].r); c != 0 {
			return c
		}
		return cmp.Compare(discs[a].id, discs[b].id)
	})
	links := map[int32][]layoutEdge{} // community -> other community (as disc index) and weight
	for pair, wt := range between {
		a, b := byID[pair[0]], byID[pair[1]]
		links[pair[0]] = append(links[pair[0]], layoutEdge{int32(b), 0, wt}) // #nosec G115 -- a disc index: there are at most as many communities as nodes, whose indexes are int32 (computeLayout's src and dst)
		links[pair[1]] = append(links[pair[1]], layoutEdge{int32(a), 0, wt}) // #nosec G115 -- a disc index: there are at most as many communities as nodes, whose indexes are int32 (computeLayout's src and dst)
	}
	for _, l := range links {
		slices.SortFunc(l, func(x, y layoutEdge) int { return cmp.Compare(x.a, y.a) })
	}
	placed := make([]bool, len(discs))
	pack := newDiscIndex(discs[order[len(order)/2]].r*2 + layoutGap)
	for _, i := range order {
		d := discs[i]
		var tx, ty, tw float64
		for _, l := range links[d.id] {
			if placed[l.a] {
				o := discs[l.a]
				// Damp heavy links so one busy neighbour does not dominate.
				wt := math.Log1p(l.w)
				tx, ty, tw = tx+o.cx*wt, ty+o.cy*wt, tw+wt
			}
		}
		if tw > 0 {
			tx, ty = tx/tw, ty/tw
		}
		d.cx, d.cy = pack.place(tx, ty, d.r)
		placed[i] = true
	}
	// Centre the whole layout on the origin.
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, d := range discs {
		minX, minY = min(minX, d.cx-d.r), min(minY, d.cy-d.r)
		maxX, maxY = max(maxX, d.cx+d.r), max(maxY, d.cy+d.r)
	}
	ox, oy := (minX+maxX)/2, (minY+maxY)/2
	for _, d := range discs {
		for j, n := range members[d.id] {
			p := d.pts[j]
			out[n] = point{x: d.cx + p.x - ox, y: d.cy + p.y - oy, ok: true}
		}
	}
	return out
}

// sunflower is the i-th point of a golden-angle spiral with about one unit
// between neighbours: deterministic, evenly spread starting positions.
func sunflower(i int, spacing float64) (float64, float64) {
	const golden = 2.399963229728653 // π(3-√5)
	r := spacing * math.Sqrt(float64(i)+0.5) * 0.6
	a := float64(i) * golden
	return r * math.Cos(a), r * math.Sin(a)
}

// forceLayout lays out n nodes with the given edges between their indexes
// by Fruchterman-Reingold with Barnes-Hut repulsion, centred on the
// origin.
func forceLayout(n int, edges []layoutEdge) []point {
	pts := make([]point, n)
	for i := range pts {
		x, y := sunflower(i, 1)
		pts[i] = point{x: x, y: y, ok: true}
	}
	if n <= 1 {
		return pts
	}
	const k = 1.0
	iters := min(150, max(40, int(300/math.Sqrt(float64(n)))+40))
	temp := math.Sqrt(float64(n)) * k * 0.2
	cool := temp / float64(iters+1)
	dx := make([]float64, n)
	dy := make([]float64, n)
	tree := newQuadTree(n)
	for range iters {
		clear(dx)
		clear(dy)
		// Repulsion between every pair, approximated by Barnes-Hut.
		tree.build(pts)
		for i := range pts {
			fx, fy := tree.repel(pts, int32(i), k*k)
			dx[i] += fx
			dy[i] += fy
		}
		// Attraction along edges, by weight.
		for _, e := range edges {
			ex, ey := pts[e.a].x-pts[e.b].x, pts[e.a].y-pts[e.b].y
			d := math.Hypot(ex, ey)
			if d == 0 {
				continue
			}
			f := d / k * min(1, max(e.w, 0.05))
			ex, ey = ex*f, ey*f
			dx[e.a] -= ex
			dy[e.a] -= ey
			dx[e.b] += ex
			dy[e.b] += ey
		}
		for i := range pts {
			d := math.Hypot(dx[i], dy[i])
			if d == 0 {
				continue
			}
			step := min(d, temp)
			pts[i].x += dx[i] / d * step
			pts[i].y += dy[i] / d * step
		}
		temp = max(temp-cool, 0.01)
	}
	var cx, cy float64
	for _, p := range pts {
		cx, cy = cx+p.x, cy+p.y
	}
	cx, cy = cx/float64(n), cy/float64(n)
	for i := range pts {
		pts[i].x -= cx
		pts[i].y -= cy
	}
	return pts
}

// quadTree approximates the repulsion of all points on one (Barnes-Hut):
// a cell far enough away, relative to its size, acts as one point of its
// total mass at its centre of mass. It is rebuilt every iteration over a
// permutation of the point indexes, without allocating.
type quadTree struct {
	perm  []int32
	cells []quadCell
}

type quadCell struct {
	cx, cy, mass float64 // centre of mass and point count
	size         float64 // side length
	child        [4]int32
	lo, hi       int32 // a leaf's points: perm[lo:hi]
	leaf         bool
}

const (
	// quadTheta trades accuracy for speed: a cell of side s at distance d
	// is approximated when s/d < quadTheta.
	quadTheta = 1.2
	// quadLeaf is the most points a leaf holds before it splits.
	quadLeaf = 8
	// quadDepth bounds the tree for (nearly) coincident points.
	quadDepth = 32
)

func newQuadTree(n int) *quadTree {
	return &quadTree{perm: make([]int32, n), cells: make([]quadCell, 0, n)}
}

func (t *quadTree) build(pts []point) {
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for i, p := range pts {
		t.perm[i] = int32(i)
		minX, minY = min(minX, p.x), min(minY, p.y)
		maxX, maxY = max(maxX, p.x), max(maxY, p.y)
	}
	t.cells = t.cells[:0]
	t.split(pts, 0, int32(len(pts)), minX, minY, max(maxX-minX, maxY-minY, 1e-9), 0) // #nosec G115 -- pts is one community's nodes, whose indexes are int32 (computeLayout's local)
}

// split builds the cell over perm[lo:hi], whose points lie in the square
// at (x0, y0) of side size, and returns its index.
func (t *quadTree) split(pts []point, lo, hi int32, x0, y0, size float64, depth int) int32 {
	id := int32(len(t.cells)) // #nosec G115 -- at most one cell per point per level (quadDepth); 2^31 cells would not fit in memory first
	t.cells = append(t.cells, quadCell{size: size, lo: lo, hi: hi})
	var cx, cy float64
	for _, i := range t.perm[lo:hi] {
		cx, cy = cx+pts[i].x, cy+pts[i].y
	}
	m := float64(hi - lo)
	t.cells[id].cx, t.cells[id].cy, t.cells[id].mass = cx/m, cy/m, m
	if hi-lo <= quadLeaf || depth >= quadDepth {
		t.cells[id].leaf = true
		return id
	}
	// Partition into quadrants: left/right of mx, then each by my.
	h := size / 2
	mx, my := x0+h, y0+h
	mid := partition(t.perm[lo:hi], func(i int32) bool { return pts[i].x < mx }) + lo
	lm := partition(t.perm[lo:mid], func(i int32) bool { return pts[i].y < my }) + lo
	rm := partition(t.perm[mid:hi], func(i int32) bool { return pts[i].y < my }) + mid
	bounds := [4][4]float64{{float64(lo), float64(lm), x0, y0}, {float64(lm), float64(mid), x0, my},
		{float64(mid), float64(rm), mx, y0}, {float64(rm), float64(hi), mx, my}}
	for q, b := range bounds {
		c := int32(-1)
		if b[0] < b[1] {
			c = t.split(pts, int32(b[0]), int32(b[1]), b[2], b[3], h, depth+1)
		}
		t.cells[id].child[q] = c
	}
	return id
}

// partition moves the elements satisfying f to the front of s and returns
// how many there are.
func partition(s []int32, f func(int32) bool) int32 {
	j := 0
	for i := range s {
		if f(s[i]) {
			s[i], s[j] = s[j], s[i]
			j++
		}
	}
	return int32(j)
}

// repel returns the repulsive force k2/d of every other point on point i,
// as a vector.
func (t *quadTree) repel(pts []point, i int32, k2 float64) (fx, fy float64) {
	px, py := pts[i].x, pts[i].y
	var stack [4*quadDepth + 8]int32
	stack[0] = 0
	n := 1
	for n > 0 {
		n--
		c := &t.cells[stack[n]]
		ex, ey := px-c.cx, py-c.cy
		d2 := ex*ex + ey*ey
		if !c.leaf && c.size*c.size < quadTheta*quadTheta*d2 {
			f := k2 * c.mass / d2
			fx, fy = fx+ex*f, fy+ey*f
			continue
		}
		if c.leaf {
			for _, j := range t.perm[c.lo:c.hi] {
				if j == i {
					continue
				}
				ex, ey := px-pts[j].x, py-pts[j].y
				d2 := ex*ex + ey*ey
				if d2 < 1e-6 {
					// Coincident points: separate them by index.
					ex, ey, d2 = 1e-3*float64(i-j), 1e-3, 1e-6
				}
				f := k2 / d2
				fx, fy = fx+ex*f, fy+ey*f
			}
			continue
		}
		for _, ch := range c.child {
			if ch >= 0 {
				stack[n] = ch
				n++
			}
		}
	}
	return fx, fy
}

// discIndex places discs without overlap: a grid of cells, each listing
// the placed discs that cover it.
type discIndex struct {
	cell  float64
	cells map[[2]int64][]int32
	discs [][3]float64 // x, y, r
}

func newDiscIndex(cell float64) *discIndex {
	return &discIndex{cell: max(cell, 1), cells: map[[2]int64][]int32{}}
}

func (x *discIndex) span(cx, cy, r float64) (int64, int64, int64, int64) {
	return int64(math.Floor((cx - r) / x.cell)), int64(math.Floor((cy - r) / x.cell)),
		int64(math.Floor((cx + r) / x.cell)), int64(math.Floor((cy + r) / x.cell))
}

func (x *discIndex) free(cx, cy, r float64) bool {
	x0, y0, x1, y1 := x.span(cx, cy, r+layoutGap)
	for i := x0; i <= x1; i++ {
		for j := y0; j <= y1; j++ {
			for _, d := range x.cells[[2]int64{i, j}] {
				o := x.discs[d]
				if math.Hypot(cx-o[0], cy-o[1]) < r+o[2]+layoutGap {
					return false
				}
			}
		}
	}
	return true
}

// place puts a disc of radius r at the free spot nearest (tx, ty) along a
// golden-angle spiral, records it, and returns its centre.
func (x *discIndex) place(tx, ty, r float64) (float64, float64) {
	spacing := max(r*0.5, 1)
	cx, cy := tx, ty
	for i := 0; !x.free(cx, cy, r); i++ {
		ox, oy := sunflower(i, spacing)
		cx, cy = tx+ox, ty+oy
	}
	id := int32(len(x.discs)) // #nosec G115 -- one disc per community, at most as many as the int32-indexed nodes
	x.discs = append(x.discs, [3]float64{cx, cy, r})
	x0, y0, x1, y1 := x.span(cx, cy, r)
	for i := x0; i <= x1; i++ {
		for j := y0; j <= y1; j++ {
			k := [2]int64{i, j}
			x.cells[k] = append(x.cells[k], id)
		}
	}
	return cx, cy
}
