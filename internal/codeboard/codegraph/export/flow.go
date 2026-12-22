package export

import (
	"cmp"
	"io"
	"slices"
	"strconv"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// FlowMermaid writes a traversal (codegraph.Service.Traverse) as a Mermaid
// flowchart: the call flow of one function when the traversal follows
// calls out of it, or what reaches it when it follows them in
// (graphify-parity.md, gap 4). Declarations are boxes labelled with their
// name and line, grouped by file; the root is highlighted. Extracted edges
// are solid, inferred ones dashed, and edge kinds other than calls are
// labelled. Nodes and edges are sorted, so the same subgraph always gives
// the same text, and every string from the graph is escaped as DiffMermaid
// escapes it.
func FlowMermaid(w io.Writer, g codegraph.Graph, sg codegraph.Subgraph) error {
	o := newOut(w)
	o.str("%% codeboard flow: ")
	o.str(commentText(g.Repo + "@" + g.Ref + " " + short(g.HeadCommit) + " from " + sg.Root.Key))
	o.str("\nflowchart LR\n")
	o.str("  classDef root fill:#fdf0d5,stroke:#E69F00,stroke-width:3px,color:#3d2a00\n")
	o.str("  classDef decl fill:#f3f4f6,stroke:#8c959f,color:#24292f\n")
	nodes := slices.Clone(sg.Nodes)
	if !slices.ContainsFunc(nodes, func(n codegraph.NodeView) bool { return n.Key == sg.Root.Key }) && sg.Root.Key != "" {
		nodes = append(nodes, sg.Root)
	}
	slices.SortFunc(nodes, func(a, b codegraph.NodeView) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.StartLine, b.StartLine), cmp.Compare(a.Key, b.Key))
	})
	id := make(map[string]string, len(nodes))
	file := ""
	open := false
	for i, n := range nodes {
		if n.File != file || i == 0 {
			if open {
				o.str("  end\n")
			}
			file, open = n.File, true
			o.str("  subgraph f" + strconv.Itoa(i) + "[\"" + mermaidText(shorten(cmp.Or(n.File, "(no file)"), 60)) + "\"]\n")
		}
		nid := "n" + strconv.Itoa(i)
		id[n.Key] = nid
		label := mermaidText(shorten(cmp.Or(n.QualifiedName, n.Name, n.Key), 60))
		if n.StartLine > 0 {
			label += "<br/>:" + strconv.Itoa(n.StartLine)
		}
		class := "decl"
		if n.Key == sg.Root.Key {
			class = "root"
		}
		o.str("    " + nid + "[\"" + label + "\"]:::" + class + "\n")
	}
	if open {
		o.str("  end\n")
	}
	if len(nodes) == 0 {
		o.str("  empty[\"nothing reached\"]:::decl\n")
		return o.flush()
	}
	edges := slices.Clone(sg.Edges)
	slices.SortFunc(edges, func(a, b codegraph.EdgeView) int {
		return cmp.Or(cmp.Compare(a.Src, b.Src), cmp.Compare(a.Dst, b.Dst), cmp.Compare(a.Kind, b.Kind))
	})
	seen := map[[2]string]bool{}
	for _, e := range edges {
		from, to := id[e.Src], id[e.Dst]
		if from == "" || to == "" || from == to || seen[[2]string{from, to}] {
			continue
		}
		seen[[2]string{from, to}] = true
		arrow := "-->"
		if e.Provenance != "" && e.Provenance != codegraph.ProvenanceExtracted {
			arrow = "-.->"
		}
		o.str("  " + from + " " + arrow)
		if e.Kind != "calls" {
			o.str("|\"" + mermaidText(e.Kind) + "\"|")
		}
		o.str(" " + to + "\n")
	}
	if sg.Capped {
		o.str("  %% capped: the traversal hit its limit; some nodes or edges are left out\n")
	}
	return o.flush()
}
