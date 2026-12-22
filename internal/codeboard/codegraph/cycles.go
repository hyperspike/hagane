package codegraph

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// ImportCycle is a set of modules that import each other, directly or
// through one another.
type ImportCycle struct {
	// Members are the modules in the cycle: packages where the language
	// has them (Go), files otherwise. Sorted.
	Members []string `json:"members"`
	Size    int      `json:"size"`
	// Path is one shortest loop through the cycle, starting and ending at
	// its first member, with the import that makes each hop.
	Path []CycleHop `json:"path"`
}

// CycleHop is one import in a cycle's path.
type CycleHop struct {
	From string `json:"from"`
	To   string `json:"to"`
	File string `json:"file"`
	Line int    `json:"line,omitempty"`
}

// Cycles lists a graph's import cycles, largest first, and how many there
// are in all. Left out:
//   - imports from test code: Go allows test files to close a cycle, and
//     tests importing what they test is not a design problem;
//   - Rust: modules of one crate may use each other freely, and Cargo
//     already rejects cycles between crates.
func (s *Service) Cycles(ctx context.Context, p memory.Principal, ref GraphRef, limit int) (Graph, []ImportCycle, int, error) {
	var out []ImportCycle
	total := 0
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		var err error
		out, err = importCycles(ctx, q, g)
		total = len(out)
		if l := clamp(limit, DefaultLimit, MaxLimit); len(out) > l {
			out = out[:l]
		}
		return err
	})
	if out == nil {
		out = []ImportCycle{}
	}
	return g, out, total, err
}

type importEdge struct {
	from, to string
	file     string
	line     int
}

func importCycles(ctx context.Context, q *db.Queries, g Graph) ([]ImportCycle, error) {
	pkgFiles, err := q.CodePackageFiles(ctx, g.ID)
	if err != nil {
		return nil, err
	}
	unit := map[string]string{}
	for _, r := range pkgFiles {
		unit[r.FileKey] = r.PackageKey
	}
	rows, err := q.CodeImportEdges(ctx, g.ID)
	if err != nil {
		return nil, err
	}
	var edges []importEdge
	for _, r := range rows {
		// Cargo rejects cycles between crates, so Rust code and Cargo
		// manifests (toml) are left out; dependency nodes are outside the
		// repository (dependencies.go).
		if isTest(r.SrcAttrs) || deref(r.SrcLanguage) == "rust" || deref(r.SrcLanguage) == "toml" || strings.HasPrefix(r.SrcKey, "dep:") {
			continue
		}
		from, to := r.SrcKey, r.DstKey
		if u, ok := unit[from]; ok {
			from = u
		}
		if u, ok := unit[to]; ok {
			to = u
		}
		if from != to {
			edges = append(edges, importEdge{from, to, r.OriginPath, intOf(r.Line)})
		}
	}
	return findCycles(edges), nil
}

// findCycles returns the strongly connected components of more than one
// module, largest first, each with a shortest loop through it.
func findCycles(edges []importEdge) []ImportCycle {
	// The first import (by file, then line) stands for each module pair.
	slices.SortFunc(edges, func(a, b importEdge) int {
		return cmp.Or(strings.Compare(a.from, b.from), strings.Compare(a.to, b.to), strings.Compare(a.file, b.file), cmp.Compare(a.line, b.line))
	})
	adj := map[string][]importEdge{}
	var nodes []string
	seen := map[string]bool{}
	for i, e := range edges {
		if i > 0 && edges[i-1].from == e.from && edges[i-1].to == e.to {
			continue
		}
		adj[e.from] = append(adj[e.from], e)
		for _, n := range []string{e.from, e.to} {
			if !seen[n] {
				seen[n] = true
				nodes = append(nodes, n)
			}
		}
	}
	slices.Sort(nodes)

	// Tarjan's algorithm, iteratively, so deep import chains cannot
	// overflow the stack.
	index := map[string]int{}
	low := map[string]int{}
	onStack := map[string]bool{}
	var stack []string
	var comps [][]string
	next := 0
	type frame struct {
		v string
		i int
	}
	for _, root := range nodes {
		if _, ok := index[root]; ok {
			continue
		}
		call := []frame{{root, 0}}
		index[root], low[root] = next, next
		next++
		stack = append(stack, root)
		onStack[root] = true
		for len(call) > 0 {
			f := &call[len(call)-1]
			if f.i < len(adj[f.v]) {
				w := adj[f.v][f.i].to
				f.i++
				if _, ok := index[w]; !ok {
					index[w], low[w] = next, next
					next++
					stack = append(stack, w)
					onStack[w] = true
					call = append(call, frame{w, 0})
				} else if onStack[w] {
					low[f.v] = min(low[f.v], index[w])
				}
				continue
			}
			v := f.v
			call = call[:len(call)-1]
			if len(call) > 0 {
				p := call[len(call)-1].v
				low[p] = min(low[p], low[v])
			}
			if low[v] == index[v] {
				var comp []string
				for {
					w := stack[len(stack)-1]
					stack = stack[:len(stack)-1]
					onStack[w] = false
					comp = append(comp, w)
					if w == v {
						break
					}
				}
				if len(comp) > 1 {
					comps = append(comps, comp)
				}
			}
		}
	}

	out := make([]ImportCycle, 0, len(comps))
	for _, comp := range comps {
		slices.Sort(comp)
		out = append(out, ImportCycle{Members: comp, Size: len(comp), Path: shortestLoop(comp, adj)})
	}
	slices.SortFunc(out, func(a, b ImportCycle) int {
		return cmp.Or(cmp.Compare(b.Size, a.Size), strings.Compare(a.Members[0], b.Members[0]))
	})
	return out
}

// shortestLoop finds a shortest path from the component's first member
// back to itself, inside the component (breadth-first, neighbours in key
// order, so the result is deterministic).
func shortestLoop(comp []string, adj map[string][]importEdge) []CycleHop {
	in := map[string]bool{}
	for _, c := range comp {
		in[c] = true
	}
	start := comp[0]
	prev := map[string]importEdge{}
	visited := map[string]bool{}
	queue := []string{start}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		for _, e := range adj[v] {
			if !in[e.to] {
				continue
			}
			if e.to == start {
				// Walk back from v to start.
				path := []CycleHop{{From: e.from, To: e.to, File: e.file, Line: e.line}}
				for x := v; x != start; {
					pe := prev[x]
					path = append(path, CycleHop{From: pe.from, To: pe.to, File: pe.file, Line: pe.line})
					x = pe.from
				}
				slices.Reverse(path)
				return path
			}
			if !visited[e.to] {
				visited[e.to] = true
				prev[e.to] = e
				queue = append(queue, e.to)
			}
		}
	}
	return nil
}
