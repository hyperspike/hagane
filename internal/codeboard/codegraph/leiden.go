package codegraph

import (
	"math/rand/v2"
	"slices"
)

// Community detection with the Leiden algorithm (Traag, Waltman and van
// Eck, "From Louvain to Leiden: guaranteeing well-connected communities",
// 2019), maximising modularity. See docs/decisions/code-graph-communities.md.

// weightedGraph is an undirected weighted graph in compressed sparse row
// form. Self-loops are stored once in self, not in the adjacency lists.
type weightedGraph struct {
	start  []int     // neighbours of i are adj[start[i]:start[i+1]]
	adj    []int32   // neighbour indices
	weight []float64 // weights, parallel to adj
	self   []float64 // self-loop weight of each node
	k      []float64 // strength: sum of incident weights, self-loops twice
	total  float64   // sum of k (twice the total edge weight)
}

func (g *weightedGraph) n() int { return len(g.k) }

// newWeightedGraph builds a graph on n nodes from undirected edges. Parallel
// edges are summed; edge direction is ignored.
func newWeightedGraph(n int, src, dst []int32, w []float64) *weightedGraph {
	g := &weightedGraph{start: make([]int, n+1), self: make([]float64, n), k: make([]float64, n)}
	deg := make([]int, n)
	for i := range src {
		if src[i] != dst[i] {
			deg[src[i]]++
			deg[dst[i]]++
		}
	}
	for i := range n {
		g.start[i+1] = g.start[i] + deg[i]
	}
	adj := make([]int32, g.start[n])
	wt := make([]float64, g.start[n])
	fill := slices.Clone(g.start[:n])
	for i := range src {
		a, b := src[i], dst[i]
		if a == b {
			g.self[a] += w[i]
			continue
		}
		adj[fill[a]], wt[fill[a]] = b, w[i]
		fill[a]++
		adj[fill[b]], wt[fill[b]] = a, w[i]
		fill[b]++
	}
	// Merge parallel edges so each neighbour appears once.
	g.adj, g.weight = adj[:0], wt[:0]
	pos := make([]int, n)
	for i := range pos {
		pos[i] = -1
	}
	out := 0
	for i := range n {
		from, to := g.start[i], g.start[i+1]
		g.start[i] = out
		for j := from; j < to; j++ {
			b := adj[j]
			if p := pos[b]; p >= g.start[i] {
				wt[p] += wt[j]
				continue
			}
			pos[b] = out
			adj[out], wt[out] = b, wt[j]
			out++
		}
	}
	g.start[n] = out
	g.adj, g.weight = adj[:out], wt[:out]
	for i := range n {
		s := 2 * g.self[i]
		for j := g.start[i]; j < g.start[i+1]; j++ {
			s += g.weight[j]
		}
		g.k[i] = s
		g.total += s
	}
	return g
}

// leidenOptions tunes leiden. The zero value is usable.
type leidenOptions struct {
	Resolution float64 // modularity resolution γ (default 1)
	Seed       uint64  // seeds node visiting order; fixed for determinism
	MaxPasses  int     // full Leiden passes, each starting from the last (default 10)
}

// leiden partitions g and returns each node's community, numbered 0..c-1
// in order of each community's lowest node index. The result depends only
// on g and opts.
func leiden(g *weightedGraph, opts leidenOptions) []int32 {
	gamma := opts.Resolution
	if gamma <= 0 {
		gamma = 1
	}
	passes := opts.MaxPasses
	if passes <= 0 {
		passes = 10
	}
	n := g.n()
	membership := make([]int32, n)
	for i := range membership {
		membership[i] = int32(i)
	}
	if n == 0 || g.total == 0 {
		return membership
	}
	rng := rand.New(rand.NewPCG(opts.Seed, 0x9e3779b97f4a7c15)) // #nosec G404 -- seeded for reproducible communities
	best := modularity(g, membership, gamma)
	for range passes {
		next := leidenPass(g, slices.Clone(membership), gamma, rng)
		q := modularity(g, next, gamma)
		if q <= best+1e-12 {
			break
		}
		membership, best = next, q
	}
	return renumber(membership)
}

// leidenPass runs one Leiden pass from an initial partition: local moving,
// refinement and aggregation, repeated until local moving changes nothing.
func leidenPass(g *weightedGraph, membership []int32, gamma float64, rng *rand.Rand) []int32 {
	// node[i] is the aggregate node that original node i belongs to.
	node := make([]int32, g.n())
	for i := range node {
		node[i] = int32(i)
	}
	cur, part := g, membership
	for {
		moveNodes(cur, part, gamma, rng)
		part = renumber(part)
		ncomm := int(slices.Max(part)) + 1
		if ncomm == cur.n() {
			// Every node is alone: nothing left to aggregate.
			break
		}
		refined := refine(cur, part, gamma, rng)
		nref := int(slices.Max(refined)) + 1
		if nref == cur.n() {
			// Refinement merged nothing: aggregation would not shrink the
			// graph, so the partition is final.
			break
		}
		// Each refined community becomes one aggregate node, starting in
		// the (unrefined) community that contains it.
		agg := make([]int32, nref)
		for i, r := range refined {
			agg[r] = part[i]
		}
		for i := range node {
			node[i] = refined[node[i]]
		}
		cur, part = aggregate(cur, refined, nref), agg
	}
	out := make([]int32, len(node))
	for i, a := range node {
		out[i] = part[a]
	}
	return out
}

// moveNodes is Leiden's fast local moving: nodes are visited from a queue
// and moved to the neighbouring community with the largest modularity
// gain; when a node moves, its neighbours outside its new community are
// queued again. It reports whether any node moved.
func moveNodes(g *weightedGraph, part []int32, gamma float64, rng *rand.Rand) bool {
	n := g.n()
	// Community ids stay below n; an empty one is always available because
	// there are at most n communities and a moving node leaves its own.
	K := make([]float64, n)
	size := make([]int, n)
	for i, c := range part {
		K[c] += g.k[i]
		size[c]++
	}
	var empty []int32
	for c := n - 1; c >= 0; c-- {
		if size[c] == 0 {
			empty = append(empty, int32(c)) // #nosec G115 -- c < n, and node indexes are int32 (weightedGraph.adj)
		}
	}
	queue := make([]int32, n)
	for i := range queue {
		queue[i] = int32(i)
	}
	rng.Shuffle(n, func(i, j int) { queue[i], queue[j] = queue[j], queue[i] })
	inQueue := make([]bool, n)
	for i := range inQueue {
		inQueue[i] = true
	}
	w := make([]float64, n) // edge weight from the current node to each community
	var touched []int32
	moved := false
	for head := 0; head < len(queue); head++ {
		v := queue[head]
		inQueue[v] = false
		old := part[v]
		touched = touched[:0]
		for j := g.start[v]; j < g.start[v+1]; j++ {
			c := part[g.adj[j]]
			if w[c] == 0 {
				touched = append(touched, c)
			}
			w[c] += g.weight[j]
		}
		kv := g.k[v]
		// Gains are relative to v sitting alone, measured with v removed.
		K[old] -= kv
		size[old]--
		if size[old] == 0 {
			empty = append(empty, old)
		}
		scale := gamma * kv / g.total
		bestC, bestGain := old, w[old]-scale*K[old]
		for _, c := range touched {
			if gain := w[c] - scale*K[c]; gain > bestGain || (gain == bestGain && c < bestC && bestC != old) {
				bestC, bestGain = c, gain
			}
		}
		if bestGain < 0 {
			// Alone is better than any neighbour community.
			bestC = empty[len(empty)-1]
		}
		if size[bestC] == 0 {
			// Only the last empty community can be chosen: either v's own,
			// just emptied, or the one taken above.
			empty = empty[:len(empty)-1]
		}
		K[bestC] += kv
		size[bestC]++
		part[v] = bestC
		for _, c := range touched {
			w[c] = 0
		}
		if bestC != old {
			moved = true
			for j := g.start[v]; j < g.start[v+1]; j++ {
				u := g.adj[j]
				if !inQueue[u] && part[u] != bestC {
					inQueue[u] = true
					queue = append(queue, u)
				}
			}
		}
	}
	return moved
}

// refine splits each community of part into well-connected subcommunities.
// Starting from singletons, each node that is still alone and well
// connected to its community merges into the well-connected subcommunity
// (within the same community) that gains the most modularity, if any
// gains. Leiden chooses among improving merges at random; choosing the
// best keeps the result deterministic and still only merges connected,
// well-connected sets.
func refine(g *weightedGraph, part []int32, gamma float64, rng *rand.Rand) []int32 {
	n := g.n()
	K := make([]float64, n) // total strength of each community of part
	for i, c := range part {
		K[c] += g.k[i]
	}
	ref := make([]int32, n)
	refK := make([]float64, n)
	// extW[s]: weight from subcommunity s to the rest of its community.
	extW := make([]float64, n)
	singleton := make([]bool, n)
	for i := range n {
		ref[i] = int32(i)
		refK[i] = g.k[i]
		singleton[i] = true
		for j := g.start[i]; j < g.start[i+1]; j++ {
			if part[g.adj[j]] == part[i] {
				extW[i] += g.weight[j]
			}
		}
	}
	order := make([]int32, n)
	for i := range order {
		order[i] = int32(i)
	}
	rng.Shuffle(n, func(i, j int) { order[i], order[j] = order[j], order[i] })
	w := make([]float64, n)
	var touched []int32
	for _, v := range order {
		if !singleton[v] {
			continue
		}
		c := part[v]
		kv := g.k[v]
		// v must be well connected to the rest of its community.
		if extW[v] < gamma*kv*(K[c]-kv)/g.total {
			continue
		}
		touched = touched[:0]
		for j := g.start[v]; j < g.start[v+1]; j++ {
			u := g.adj[j]
			if part[u] != c {
				continue
			}
			s := ref[u]
			if w[s] == 0 {
				touched = append(touched, s)
			}
			w[s] += g.weight[j]
		}
		scale := gamma * kv / g.total
		bestS, bestGain := ref[v], 0.0
		for _, s := range touched {
			if s == ref[v] {
				continue
			}
			// Only well-connected subcommunities are merge targets.
			if extW[s] < gamma*refK[s]*(K[c]-refK[s])/g.total {
				continue
			}
			if gain := w[s] - scale*refK[s]; gain > bestGain || (gain == bestGain && gain > 0 && s < bestS) {
				bestS, bestGain = s, gain
			}
		}
		if bestS != ref[v] {
			old := ref[v]
			ref[v] = bestS
			singleton[bestS] = false
			refK[bestS] += kv
			refK[old] = 0
			// The merged set's external weight loses the edges between v
			// and bestS (counted on both sides) and gains v's others.
			extW[bestS] += extW[v] - 2*w[bestS]
		}
		for _, s := range touched {
			w[s] = 0
		}
	}
	return renumber(ref)
}

// aggregate collapses each community of part (numbered 0..nc-1) into one
// node.
func aggregate(g *weightedGraph, part []int32, nc int) *weightedGraph {
	var src, dst []int32
	var wt []float64
	for i := range g.n() {
		a := part[i]
		if g.self[i] != 0 {
			src, dst, wt = append(src, a), append(dst, a), append(wt, g.self[i])
		}
		for j := g.start[i]; j < g.start[i+1]; j++ {
			u := g.adj[j]
			if int32(i) > u {
				continue // each undirected edge once
			}
			src, dst, wt = append(src, a), append(dst, part[u]), append(wt, g.weight[j])
		}
	}
	return newWeightedGraph(nc, src, dst, wt)
}

// modularity is Newman's modularity with resolution gamma.
func modularity(g *weightedGraph, part []int32, gamma float64) float64 {
	if g.total == 0 {
		return 0
	}
	internal := map[int32]float64{}
	K := map[int32]float64{}
	for i := range g.n() {
		c := part[i]
		K[c] += g.k[i]
		internal[c] += 2 * g.self[i]
		for j := g.start[i]; j < g.start[i+1]; j++ {
			if part[g.adj[j]] == c {
				internal[c] += g.weight[j]
			}
		}
	}
	q := 0.0
	for c, k := range K {
		q += internal[c] - gamma*k*k/g.total
	}
	return q / g.total
}

// renumber maps community ids to 0..c-1 in order of first appearance.
func renumber(part []int32) []int32 {
	ids := make(map[int32]int32, len(part))
	out := make([]int32, len(part))
	for i, c := range part {
		id, ok := ids[c]
		if !ok {
			id = int32(len(ids)) // #nosec G115 -- at most one id per node, and node indexes are int32
			ids[c] = id
		}
		out[i] = id
	}
	return out
}
