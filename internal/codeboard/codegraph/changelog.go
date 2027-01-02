package codegraph

import (
	"context"
	"hash/maphash"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// maxLoggedChanges is the most change rows one ingest records (migration
// 00019). The ingest's counts stay exact beyond it; graph_diff then says
// its lists are incomplete.
const maxLoggedChanges = 10000

// Edges out of a graph's changed files, read before an ingest replaces
// them. Streamed rather than collected: a full re-ingest reads every edge.
// contains and method edges follow from node changes and are not logged,
// as graph_diff leaves them out between branches; similarity edges are the
// graph worker's, not the ingest's.
const (
	changeLogEdgesSQL = `
WITH n AS (SELECT m.id FROM code_nodes m WHERE m.graph_id = $1 AND m.file_path = ANY($2::text[])),
     ids AS (SELECT x.id FROM code_edges x WHERE x.graph_id = $1 AND x.origin_path = ANY($2::text[])
             UNION SELECT e.id FROM code_edges e JOIN n ON e.src = n.id
             UNION SELECT e.id FROM code_edges e JOIN n ON e.dst = n.id)
SELECT s.key, e.kind, d.key, e.origin_path, e.provenance, coalesce(e.line, 0)
FROM code_edges e JOIN ids ON ids.id = e.id JOIN code_nodes s ON s.id = e.src JOIN code_nodes d ON d.id = e.dst
WHERE e.kind NOT IN ('contains', 'method', 'semantically_similar_to', 'changes_with', 'member', 'documents', 'documented_in')`
	changeLogAllEdgesSQL = `
SELECT s.key, e.kind, d.key, e.origin_path, e.provenance, coalesce(e.line, 0)
FROM code_edges e JOIN code_nodes s ON s.id = e.src JOIN code_nodes d ON d.id = e.dst
WHERE e.graph_id = $1 AND e.kind NOT IN ('contains', 'method', 'semantically_similar_to', 'changes_with', 'member', 'documents', 'documented_in')`
)

func loggedEdgeKind(kind string) bool {
	return kind != "contains" && kind != "method" && kind != SimilarKind && kind != ChangesWithKind && kind != MemberKind &&
		kind != DocumentsKind && kind != DocumentedInKind
}

// changeCounts are an ingest's exact change counts.
type changeCounts struct {
	nodesAdded, nodesRemoved, nodesChanged, edgesAdded, edgesRemoved int32
}

// changeLog records what one ingest adds, removes and changes, by key, so
// graph_diff can compare two commits of a branch whose graph holds only
// the head. It reads the nodes and edges the ingest can touch before the
// ingest writes, then is told each node upserted and each edge inserted.
//
// The planning file (PlanningPath) is left out: issues and projects are
// not code, and the log is every reader's, while a private project's
// nodes are not.
//
// Edges are compared by fingerprint (a 64-bit hash of source key, kind
// and target key), so a full re-ingest of a million edges holds two hash
// sets, not the edges.
type changeLog struct {
	seed  maphash.Seed
	full  bool
	paths map[string]bool
	keep  map[string]bool
	// before holds the nodes the ingest can touch, by key.
	before map[string]priorNode
	// replaced fingerprints the logged edges the ingest deletes by origin
	// and re-inserts if they are extracted again.
	replaced map[uint64]struct{}

	counts    changeCounts
	rows      db.InsertCodeGraphChangesParams
	truncated bool
}

type priorNode struct {
	kind, file string
	sig        uint64
}

// newChangeLog prepares the log of an ingest replacing sum's paths (every
// path when full) and reads the graph's state before the ingest writes.
func newChangeLog(ctx context.Context, tx postgres.Tx, graph uuid.UUID, full bool, sum partSummary, src parts) (*changeLog, error) {
	c := &changeLog{seed: maphash.MakeSeed(), full: full, paths: make(map[string]bool, len(sum.paths)),
		keep: make(map[string]bool, len(sum.keep)), before: map[string]priorNode{}, replaced: map[uint64]struct{}{}}
	for _, p := range sum.paths {
		c.paths[p] = true
	}
	for _, k := range sum.keep {
		c.keep[k] = true
	}
	if err := c.readNodes(ctx, tx.Q, graph, sum); err != nil {
		return nil, err
	}
	// Removed nodes, in key order so the log is deterministic.
	var gone []string
	for k, n := range c.before {
		if (full || c.paths[n.file]) && !c.keep[k] && n.file != PlanningPath {
			gone = append(gone, k)
		}
	}
	slices.Sort(gone)
	removed := make(map[string]bool, len(gone))
	for _, k := range gone {
		removed[k] = true
		n := c.before[k]
		c.counts.nodesRemoved++
		c.add("removed", "node", n.kind, k, "", n.file, "", 0, "")
	}
	// The edges the ingest extracts, by fingerprint.
	extracted := map[uint64]struct{}{}
	for i := range src.n {
		part, err := src.get(ctx, i)
		if err != nil {
			return nil, err
		}
		for _, f := range part.Files {
			for _, e := range f.Edges {
				if loggedEdgeKind(e.Kind) {
					extracted[c.edgeFP(e.Src, e.Kind, e.Dst)] = struct{}{}
				}
			}
		}
	}
	if err := c.readEdges(ctx, tx, graph, sum.paths, removed, extracted); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *changeLog) readNodes(ctx context.Context, q *db.Queries, graph uuid.UUID, sum partSummary) error {
	put := func(key, kind, file string, sig *string) {
		c.before[key] = priorNode{kind: kind, file: file, sig: c.sigFP(deref(sig))}
	}
	if c.full {
		rows, err := q.CodeAllNodesForChangeLog(ctx, graph)
		for _, r := range rows {
			put(r.Key, r.Kind, r.FilePath, r.Signature)
		}
		return access.MapDBError(err)
	}
	rows, err := q.CodeNodesForChangeLog(ctx, db.CodeNodesForChangeLogParams{GraphID: graph, Paths: sum.paths, Keys: sum.keep})
	for _, r := range rows {
		put(r.Key, r.Kind, r.FilePath, r.Signature)
	}
	return access.MapDBError(err)
}

// readEdges logs the edges the ingest removes: those into or out of a
// removed node, and those it replaces by origin without extracting again.
// It remembers the replaced edges, so inserts can tell re-extracted edges
// from new ones.
func (c *changeLog) readEdges(ctx context.Context, tx postgres.Tx, graph uuid.UUID, paths []string,
	removed map[string]bool, extracted map[uint64]struct{}) error {
	sql, args := changeLogEdgesSQL, []any{graph, paths}
	if c.full {
		sql, args = changeLogAllEdgesSQL, []any{graph}
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return access.MapDBError(err)
	}
	defer rows.Close()
	var src, kind, dst, origin, prov string
	var line int32
	for rows.Next() {
		if err := rows.Scan(&src, &kind, &dst, &origin, &prov, &line); err != nil {
			return err
		}
		if origin == PlanningPath {
			continue
		}
		fp := c.edgeFP(src, kind, dst)
		byOrigin := c.full || c.paths[origin]
		if byOrigin {
			c.replaced[fp] = struct{}{}
		}
		_, again := extracted[fp]
		if removed[src] || removed[dst] || (byOrigin && !again) {
			c.counts.edgesRemoved++
			c.add("removed", "edge", kind, src, dst, origin, prov, line, "")
		}
	}
	return access.MapDBError(rows.Err())
}

// node records an upserted node as added or changed.
func (c *changeLog) node(file string, n Node) {
	if file == PlanningPath {
		return
	}
	prev, ok := c.before[n.Key]
	if !ok {
		c.counts.nodesAdded++
		c.add("added", "node", n.Kind, n.Key, "", file, "", 0, "")
		return
	}
	var fields []string
	if prev.kind != n.Kind {
		fields = append(fields, "kind")
	}
	if prev.sig != c.sigFP(n.Signature) {
		fields = append(fields, "signature")
	}
	if prev.file != file {
		fields = append(fields, "file")
	}
	if len(fields) > 0 {
		c.counts.nodesChanged++
		c.add("changed", "node", n.Kind, n.Key, "", file, "", 0, strings.Join(fields, ","))
	}
}

// edge records an inserted edge as added unless it was only re-extracted.
func (c *changeLog) edge(src, kind, dst, origin, prov string, line int32) {
	if !loggedEdgeKind(kind) || origin == PlanningPath {
		return
	}
	if _, ok := c.replaced[c.edgeFP(src, kind, dst)]; ok {
		return
	}
	c.counts.edgesAdded++
	c.add("added", "edge", kind, src, dst, origin, prov, line, "")
}

func (c *changeLog) add(change, item, kind, key, dst, file, prov string, line int32, fields string) {
	if len(c.rows.Seqs) >= maxLoggedChanges {
		c.truncated = true
		return
	}
	r := &c.rows
	r.Seqs = append(r.Seqs, int32(len(r.Seqs))) // #nosec G115 -- add stops at maxLoggedChanges (10,000) rows
	r.Changes = append(r.Changes, change)
	r.Items = append(r.Items, item)
	r.Kinds = append(r.Kinds, kind)
	r.Keys = append(r.Keys, key)
	r.DstKeys = append(r.DstKeys, dst)
	r.FilePaths = append(r.FilePaths, file)
	r.Provenances = append(r.Provenances, prov)
	r.Lines = append(r.Lines, line)
	r.Fields = append(r.Fields, fields)
}

// write stores the log under the ingest's commit row.
func (c *changeLog) write(ctx context.Context, q *db.Queries, commit, org, repo, graph uuid.UUID) error {
	all := c.rows
	for lo := 0; lo < len(all.Seqs); lo += batchSize {
		hi := min(lo+batchSize, len(all.Seqs))
		if err := q.InsertCodeGraphChanges(ctx, db.InsertCodeGraphChangesParams{
			CommitID: commit, OrgID: org, RepoID: repo, GraphID: graph,
			Seqs: all.Seqs[lo:hi], Changes: all.Changes[lo:hi], Items: all.Items[lo:hi], Kinds: all.Kinds[lo:hi],
			Keys: all.Keys[lo:hi], DstKeys: all.DstKeys[lo:hi], FilePaths: all.FilePaths[lo:hi],
			Provenances: all.Provenances[lo:hi], Lines: all.Lines[lo:hi], Fields: all.Fields[lo:hi],
		}); err != nil {
			return access.MapDBError(err)
		}
	}
	return nil
}

func (c *changeLog) edgeFP(src, kind, dst string) uint64 {
	// maphash.Hash writes never fail.
	var h maphash.Hash
	h.SetSeed(c.seed)
	_, _ = h.WriteString(src)
	_ = h.WriteByte(0)
	_, _ = h.WriteString(kind)
	_ = h.WriteByte(0)
	_, _ = h.WriteString(dst)
	return h.Sum64()
}

func (c *changeLog) sigFP(sig string) uint64 { return maphash.String(c.seed, sig) }
