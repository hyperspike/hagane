package codegraph

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// maxHistoryChanges is the most logged changes History reads. A longer
// range is refused rather than slowly netted; a branch diff (Diff) costs
// the same however far apart the graphs are.
const maxHistoryChanges = 200000

var commitPrefix = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// History compares a branch's graph at an earlier ingested commit (since,
// a full SHA or a unique prefix of at least 7 characters) with its head,
// from the change log each ingest records (changelog.go). The result has
// the same shape as Diff, with Base the same graph as of since. Changes are
// netted across the range: a node added and then removed is not listed.
// Old signatures are not kept, so changed nodes say which fields changed
// and give the current signature only.
func (s *Service) History(ctx context.Context, p memory.Principal, ref GraphRef, since string, limit int) (GraphDiff, error) {
	since = strings.ToLower(strings.TrimSpace(since))
	if !commitPrefix.MatchString(since) {
		return GraphDiff{}, invalidf("since must be a commit SHA or a prefix of at least 7 hex digits")
	}
	limit = clamp(limit, DefaultDiffLimit, MaxLimit)
	var d GraphDiff
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		d.Head = g
		from, err := q.FindCodeGraphCommit(ctx, db.FindCodeGraphCommitParams{GraphID: g.ID, Prefix: since + "%"})
		if err != nil {
			return err
		}
		if len(from) == 0 {
			return invalidf("%s was never ingested on %s@%s; graph_list shows the head, and base compares branches", since, g.Repo, g.Ref)
		}
		for _, f := range from[1:] {
			if f.CommitSha != from[0].CommitSha {
				return invalidf("%s matches several ingested commits; give more digits", since)
			}
		}
		base := from[0]
		if base.StateVersion == nil {
			return invalidf("%s was ingested before Codeboard kept ingest history; diff from a later commit, or compare branches with base",
				shortSHA(base.CommitSha))
		}
		d.Base = Graph{ID: g.ID, Repo: g.Repo, Ref: g.Ref, HeadCommit: base.CommitSha, Extractor: base.Extractor,
			StateVersion: *base.StateVersion}
		commits, err := q.CodeGraphCommitsAfter(ctx, db.CodeGraphCommitsAfterParams{GraphID: g.ID, After: *base.StateVersion})
		if err != nil {
			return err
		}
		d.Ingests = len(commits)
		if len(commits) > 0 {
			// Changes older than the retention period may have been pruned
			// (migration 00021); a partial diff would mislead.
			days, err := q.CodeChangeLogRetentionDays(ctx)
			if err != nil {
				return err
			}
			if cut := time.Now().AddDate(0, 0, -int(days)); commits[0].IngestedAt.Before(cut) {
				return invalidf("changes from before %s are past the %d-day change log retention; diff from a later commit, "+
					"or compare branches with base", cut.UTC().Format(time.DateOnly), days)
			}
		}
		ids := make([]uuid.UUID, 0, len(commits))
		total := int64(0)
		extractors := map[string]bool{base.Extractor: true}
		for _, c := range commits {
			if c.NodesAdded == nil {
				return invalidf("ingest %s has no change log; diff from a later commit, or compare branches with base", shortSHA(c.CommitSha))
			}
			total += int64(min(maxLoggedChanges, *c.NodesAdded+*c.NodesRemoved+*c.NodesChanged+*c.EdgesAdded+*c.EdgesRemoved))
			d.Incomplete = d.Incomplete || c.ChangesTruncated
			extractors[c.Extractor] = true
			ids = append(ids, c.ID)
		}
		if total > maxHistoryChanges {
			return invalidf("%d logged changes since %s are too many to net; diff from a later commit, or compare branches with base",
				total, shortSHA(base.CommitSha))
		}
		if len(extractors) > 1 {
			d.Warning = "the range spans extractor versions, so some differences come from the extractor"
		}
		if d.Incomplete {
			d.Warning = strings.TrimPrefix(d.Warning+"; an ingest in the range changed more than "+
				"its log keeps, so some changes are missing", "; ")
		}
		if len(ids) == 0 {
			return nil
		}
		rows, err := q.CodeGraphChangesOf(ctx, db.CodeGraphChangesOfParams{GraphID: g.ID, Commits: ids})
		if err != nil {
			return err
		}
		nodes, edges := netChanges(rows)
		return d.fill(ctx, q, g, nodes, edges, limit)
	})
	d.Head = g
	d.Files = nonNilSlice(d.Files)
	d.NodeChanges = nonNilSlice(d.NodeChanges)
	d.EdgeChanges = nonNilSlice(d.EdgeChanges)
	return d, err
}

// netted is one node's or edge's history over a range: whether it existed
// before the range and exists after it.
type netted struct {
	seen, existed, exists, recreated bool
	kind, file, prov                 string
	line                             int32
	fields                           []string
}

type edgeID struct{ src, kind, dst string }

// apply folds one logged change into n.
func (n *netted) apply(r db.CodeGraphChangesOfRow) {
	if !n.seen {
		n.seen, n.existed = true, r.Change != "added"
	}
	switch r.Change {
	case "added":
		n.recreated = n.recreated || n.existed
		n.exists = true
	case "removed":
		n.exists = false
	case "changed":
		n.exists = true
		for _, f := range r.Fields {
			if !slices.Contains(n.fields, f) {
				n.fields = append(n.fields, f)
			}
		}
	}
	n.kind, n.file, n.prov, n.line = r.Kind, r.FilePath, deref(r.Provenance), intOr0(r.Line)
}

func intOr0(p *int32) int32 {
	if p == nil {
		return 0
	}
	return *p
}

// change is the net change, or "" if there is none.
func (n *netted) change() string {
	switch {
	case !n.existed && n.exists:
		return "added"
	case n.existed && !n.exists:
		return "removed"
	case n.existed && (len(n.fields) > 0 || n.recreated):
		return "changed"
	}
	return ""
}

// netChanges folds logged changes, oldest first, into each node's and
// edge's net change over the range.
func netChanges(rows []db.CodeGraphChangesOfRow) (map[string]*netted, map[edgeID]*netted) {
	nodes, edges := map[string]*netted{}, map[edgeID]*netted{}
	for _, r := range rows {
		var n *netted
		if r.Item == "node" {
			if n = nodes[r.Key]; n == nil {
				n = &netted{}
				nodes[r.Key] = n
			}
		} else {
			id := edgeID{r.Key, r.Kind, deref(r.DstKey)}
			if n = edges[id]; n == nil {
				n = &netted{}
				edges[id] = n
			}
		}
		n.apply(r)
	}
	return nodes, edges
}

// fill sets d's counts and lists from netted changes, ordered as Diff
// orders them: nodes by file and key, edges rewired first.
func (d *GraphDiff) fill(ctx context.Context, q *db.Queries, g Graph, nodes map[string]*netted, edges map[edgeID]*netted, limit int) error {
	var nc []NodeChange
	appeared := map[string]bool{} // added or removed over the range
	files := map[string]*FileDiff{}
	for key, n := range nodes {
		ch := n.change()
		if ch == "" {
			continue
		}
		c := NodeChange{Change: ch, Key: key, Kind: n.kind, File: n.file}
		f := files[n.file]
		if f == nil {
			f = &FileDiff{File: n.file}
			files[n.file] = f
		}
		switch ch {
		case "added":
			d.Nodes.Added++
			f.Added++
			appeared[key] = true
		case "removed":
			d.Nodes.Removed++
			f.Removed++
			appeared[key] = true
		default:
			d.Nodes.Changed++
			f.Changed++
			c.Fields = slices.Clone(n.fields)
			if n.recreated && len(c.Fields) == 0 {
				c.Fields = []string{"recreated"}
			}
			slices.Sort(c.Fields)
		}
		nc = append(nc, c)
	}
	fl := make([]FileDiff, 0, len(files))
	for _, f := range files {
		fl = append(fl, *f)
	}
	slices.SortFunc(fl, func(a, b FileDiff) int {
		return cmp.Or(cmp.Compare(b.Added+b.Removed+b.Changed, a.Added+a.Removed+a.Changed), strings.Compare(a.File, b.File))
	})
	d.Files = fl[:min(len(fl), maxDiffFiles)]
	slices.SortFunc(nc, func(a, b NodeChange) int {
		return cmp.Or(strings.Compare(a.File, b.File), strings.Compare(a.Key, b.Key))
	})

	var ec []EdgeChange
	for id, n := range edges {
		ch := n.change()
		if ch != "added" && ch != "removed" {
			continue
		}
		e := EdgeChange{Change: ch, Src: id.src, Kind: id.kind, Dst: id.dst, Provenance: n.prov, File: n.file,
			Line: int(n.line), Rewired: !appeared[id.src] && !appeared[id.dst]}
		switch ch {
		case "added":
			d.Edges.Added++
			if e.Rewired {
				d.Edges.RewiredAdded++
			}
		default:
			d.Edges.Removed++
			if e.Rewired {
				d.Edges.RewiredRemoved++
			}
		}
		ec = append(ec, e)
	}
	slices.SortFunc(ec, func(a, b EdgeChange) int {
		rw := func(e EdgeChange) int {
			if e.Rewired {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(rw(a), rw(b)), strings.Compare(a.Change, b.Change), strings.Compare(a.File, b.File),
			strings.Compare(a.Src, b.Src), strings.Compare(a.Kind, b.Kind), strings.Compare(a.Dst, b.Dst))
	})
	d.Capped = len(nc) > limit || len(ec) > limit
	nc, ec = nc[:min(len(nc), limit)], ec[:min(len(ec), limit)]

	// Current signatures of the listed nodes that still exist.
	var keys []string
	for _, c := range nc {
		if c.Change != "removed" {
			keys = append(keys, c.Key)
		}
	}
	if len(keys) > 0 {
		cur, err := q.CodeNodesByKeys(ctx, db.CodeNodesByKeysParams{GraphID: g.ID, Keys: keys})
		if err != nil {
			return err
		}
		sig := make(map[string]string, len(cur))
		for _, r := range cur {
			sig[r.Key] = deref(r.Signature)
		}
		for i := range nc {
			if nc[i].Change != "removed" {
				nc[i].NewSignature = sig[nc[i].Key]
			}
		}
	}
	d.NodeChanges, d.EdgeChanges = nc, ec
	return nil
}
