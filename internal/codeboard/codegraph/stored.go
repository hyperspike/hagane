package codegraph

// StoredNode is a node as ingest stores it: its signature and summary
// truncated, fields that carry credentials dropped, and test files' marks
// inherited (validate.go). Test is what tools report for it.
type StoredNode struct {
	Node
	File, Language string
	Test           *TestInfo
	// UnlinkedCalls, UnresolvedCalls, UnresolvedImports, Complexity and
	// Nesting are as NodeView reports them.
	UnlinkedCalls, UnresolvedCalls, UnresolvedImports int
	Complexity, Nesting                               int
}

// StoredNodes returns the nodes of files as an ingest of them would store
// them, so a client's local index of its own extraction holds the same
// text the server does (docs/decisions/client-graph-index.md). It fails
// where the ingest would refuse the files.
func StoredNodes(files []File) ([]StoredNode, error) {
	v := &validated{attrs: map[string]string{}}
	var out []StoredNode
	for i := range files {
		f := files[i]
		f.Nodes = append([]Node(nil), f.Nodes...)
		for j := range f.Nodes {
			if err := v.validNode(f.Path, &f.Nodes[j]); err != nil {
				return nil, err
			}
		}
		v.inheritMarks(&f)
		for _, n := range f.Nodes {
			s := StoredNode{Node: n, File: f.Path, Language: f.Language, Test: testInfo([]byte(v.attrs[n.Key]))}
			a := measuredAttrs([]byte(v.attrs[n.Key]))
			s.UnlinkedCalls, s.UnresolvedCalls, s.Complexity, s.Nesting = a.Unlinked, a.Unresolved, a.Complexity, a.Nesting
			s.UnresolvedImports = a.UnresolvedImports
			s.Attrs = nil // stored as JSON in v.attrs; only Test is reported
			out = append(out, s)
		}
	}
	return out, nil
}

// ListSummary is a summary as listings report it (graph_find and the
// rest): truncated to maxSummaryInList bytes on a rune boundary.
func ListSummary(s string) string { return truncate(s, maxSummaryInList) }
