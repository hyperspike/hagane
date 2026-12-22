package codegraph

import (
	"context"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Diff limits.
const (
	DefaultDiffLimit = 50
	maxDiffFiles     = 50
)

// GraphDiff is what changes structurally from one branch's graph to
// another's: nodes added, removed or changed (kind or signature), and
// edges added or removed, matched by key.
type GraphDiff struct {
	Base Graph `json:"base"`
	Head Graph `json:"head"`
	// Warning is set when the graphs come from different extractor
	// versions: some differences are then the extractor's, not the code's.
	Warning string     `json:"warning,omitempty"`
	Nodes   DiffCounts `json:"nodes"`
	Edges   EdgeCounts `json:"edges"`
	// Files lists the files with node changes, most changed first.
	Files       []FileDiff   `json:"files"`
	NodeChanges []NodeChange `json:"node_changes"`
	EdgeChanges []EdgeChange `json:"edge_changes"`
	// Capped means some node or edge changes were left out of the lists
	// (the counts are complete).
	Capped bool `json:"capped,omitempty"`
	// Ingests is how many ingests a diff from ingest history (History)
	// spans.
	Ingests int `json:"ingests,omitempty"`
	// Incomplete means an ingest in the range changed more than its log
	// keeps, so counts and lists miss some changes.
	Incomplete bool `json:"incomplete,omitempty"`
	// Rules are the head's architecture rule violations the change
	// introduces and fixes, when the head has rules (code-graph-rules.md).
	// A diff from ingest history has none: the graph at an older commit
	// cannot be rebuilt.
	Rules *RulesDiff `json:"rules,omitempty"`
	// Hotspots are the hotspots the head adds, makes more complex and
	// fixes against the base (HotspotDiff), when either has any. A diff
	// from ingest history has none.
	Hotspots *HotspotDiff `json:"hotspots,omitempty"`
}

// DiffCounts counts node changes.
type DiffCounts struct {
	Added   int64 `json:"added"`
	Removed int64 `json:"removed"`
	Changed int64 `json:"changed"`
}

// EdgeCounts counts edge changes. Rewired edges join nodes present in both
// graphs: new or dropped connections in existing code, rather than edges
// that come and go with added or removed nodes.
type EdgeCounts struct {
	Added          int64 `json:"added"`
	Removed        int64 `json:"removed"`
	RewiredAdded   int64 `json:"rewired_added"`
	RewiredRemoved int64 `json:"rewired_removed"`
}

// FileDiff counts a file's node changes.
type FileDiff struct {
	File    string `json:"file"`
	Added   int64  `json:"added"`
	Removed int64  `json:"removed"`
	Changed int64  `json:"changed"`
}

// NodeChange is one added, removed or changed node.
type NodeChange struct {
	Change       string `json:"change"`
	Key          string `json:"key"`
	Kind         string `json:"kind"`
	File         string `json:"file"`
	OldSignature string `json:"old_signature,omitempty"`
	NewSignature string `json:"new_signature,omitempty"`
	// Fields says what changed on a changed node in a diff from ingest
	// history: kind, signature, file, or recreated (removed and added
	// again in the range). Old signatures are not kept.
	Fields []string `json:"fields,omitempty"`
}

// EdgeChange is one added or removed edge.
type EdgeChange struct {
	Change     string `json:"change"`
	Src        string `json:"src"`
	Kind       string `json:"edge_kind"`
	Dst        string `json:"dst"`
	Provenance string `json:"provenance"`
	File       string `json:"file"`
	Line       int    `json:"line,omitempty"`
	Rewired    bool   `json:"rewired"`
}

// Diff compares two graphs of one repository, usually a branch (head)
// against the branch it will merge into (base, default main or master).
// Codeboard keeps one graph per branch head, not per commit, so a diff is
// between branches, not between two ingests of one branch. Both graphs
// must be visible to p; contains and method edges are left out, since
// they follow from node changes.
func (s *Service) Diff(ctx context.Context, p memory.Principal, scope, repo, base, head string, limit int) (GraphDiff, error) {
	head = strings.TrimSpace(head)
	if head == "" {
		return GraphDiff{}, invalidf("head is required (the branch to compare)")
	}
	limit = clamp(limit, DefaultDiffLimit, MaxLimit)
	var d GraphDiff
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		q := tx.Q
		var err error
		if d.Head, err = resolveGraph(ctx, q, GraphRef{Scope: scope, Repo: repo, Ref: head}); err != nil {
			return err
		}
		// The base defaults to the head repository's main or master graph.
		if d.Base, err = resolveGraph(ctx, q, GraphRef{Scope: scope, Repo: d.Head.Repo, Ref: strings.TrimSpace(base)}); err != nil {
			return err
		}
		if d.Base.ID == d.Head.ID {
			return invalidf("base and head are the same graph (%s@%s)", d.Head.Repo, d.Head.Ref)
		}
		if d.Base.Extractor != d.Head.Extractor {
			d.Warning = "the graphs were extracted by different versions (" + d.Base.Extractor + " and " + d.Head.Extractor +
				"), so some differences come from the extractor; re-sync both branches for a clean diff"
		}
		files, err := q.CodeNodeDiffFiles(ctx, db.CodeNodeDiffFilesParams{Base: d.Base.ID, Head: d.Head.ID})
		if err != nil {
			return err
		}
		for i, f := range files {
			d.Nodes.Added += f.Added
			d.Nodes.Removed += f.Removed
			d.Nodes.Changed += f.Changed
			if i < maxDiffFiles {
				d.Files = append(d.Files, FileDiff{File: f.FilePath, Added: f.Added, Removed: f.Removed, Changed: f.Changed})
			}
		}
		nodes, err := q.CodeNodeDiff(ctx, db.CodeNodeDiffParams{Base: d.Base.ID, Head: d.Head.ID, MaxRows: int32(limit)})
		if err != nil {
			return err
		}
		for _, n := range nodes {
			d.NodeChanges = append(d.NodeChanges, NodeChange{Change: n.Change, Key: n.Key, Kind: n.Kind, File: n.FilePath,
				OldSignature: deref(n.OldSignature), NewSignature: deref(n.NewSignature)})
		}
		counts, err := q.CodeEdgeDiffCounts(ctx, db.CodeEdgeDiffCountsParams{Base: d.Base.ID, Head: d.Head.ID})
		if err != nil {
			return err
		}
		for _, c := range counts {
			rewired := c.Rewired != nil && *c.Rewired
			switch {
			case c.Change == "added" && rewired:
				d.Edges.RewiredAdded += c.Edges
			case c.Change == "removed" && rewired:
				d.Edges.RewiredRemoved += c.Edges
			}
			if c.Change == "added" {
				d.Edges.Added += c.Edges
			} else {
				d.Edges.Removed += c.Edges
			}
		}
		edges, err := q.CodeEdgeDiff(ctx, db.CodeEdgeDiffParams{Base: d.Base.ID, Head: d.Head.ID, MaxRows: int32(limit)})
		if err != nil {
			return err
		}
		for _, e := range edges {
			d.EdgeChanges = append(d.EdgeChanges, EdgeChange{Change: e.Change, Src: e.Src, Kind: e.Kind, Dst: e.Dst,
				Provenance: e.Provenance, File: e.OriginPath, Line: intOf(e.Line), Rewired: e.Rewired != nil && *e.Rewired})
		}
		d.Capped = int64(len(nodes)) < d.Nodes.Added+d.Nodes.Removed+d.Nodes.Changed ||
			int64(len(edges)) < d.Edges.Added+d.Edges.Removed
		if d.Rules, err = rulesDiff(ctx, q, d.Base, d.Head); err != nil {
			return err
		}
		d.Hotspots, err = hotspotDiff(ctx, q, d.Base.ID, d.Head.ID)
		return err
	})
	d.Files = nonNilSlice(d.Files)
	d.NodeChanges = nonNilSlice(d.NodeChanges)
	d.EdgeChanges = nonNilSlice(d.EdgeChanges)
	return d, err
}
