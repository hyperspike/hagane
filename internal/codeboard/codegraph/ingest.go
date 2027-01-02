package codegraph

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Service reads and writes code graphs as the app role, under RLS.
type Service struct {
	pool *pgxpool.Pool
	// Semantic enables SearchNodes; the zero value disables it.
	Semantic Semantic
	// Observer, when set, receives lookup measurements (observe.go).
	Observer LookupObserver
	// QueryTimeout bounds each graph read: zero is DefaultQueryTimeout,
	// negative is no limit.
	QueryTimeout time.Duration
	// DependencyPool, when set, serves reads of dependency graphs
	// (GraphRef.Dependency). pgGraph projects the dependency tier as its own
	// graph, and a backend holds one graph loaded (migration 00056): on the
	// app pool, every switch between them would reload one (2.1 s for the
	// LAN stack's tier). It must connect as the app pool does.
	DependencyPool *pgxpool.Pool
	// Files, when set, reads a repo graph's file at the commit the graph
	// reflects, in place of the stored source (code_blobs): Hagane reads
	// it from gitdb, where its readers read it anyway. Dependency graphs
	// keep their stored source. A file that can't be read as text is an
	// *ErrSourceUnavailable.
	Files func(ctx context.Context, commit, path string) (string, error)
}

// NewService returns a code graph service on the app pool.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// Ingest applies one commit's extraction to the graph of in.Repo at in.Ref,
// creating the repository and graph on first use. In one transaction it:
//
//  1. requires write on the repo (an unreadable repo is ErrNotFound);
//  2. locks the graph and checks in.BaseCommit against the current head
//     (*ConflictError if another client moved it);
//  3. deletes edges that originate in the changed and removed files;
//  4. upserts the files' nodes by key, leaving unchanged rows untouched so
//     ids stay stable and pgGraph's sync log sees only real changes;
//  5. deletes nodes of those files that were not extracted again, which
//     also removes edges into them;
//  6. inserts the files' edges, resolving target keys against the ingest
//     and the existing graph (unknown targets are counted and dropped);
//  7. advances the head, marks analytics due, enqueues symbol embedding
//     for each enabled model, and logs the ingest.
//
// With in.Full, steps 3 and 5 apply to the whole graph. Every ingest after
// the first also records which nodes and edges it added, removed or
// changed (changelog.go), for graph_diff between two commits.
func (s *Service) Ingest(ctx context.Context, p access.Caller, in IngestInput) (IngestResult, error) {
	v, err := validate(in)
	if err != nil {
		return IngestResult{}, err
	}
	var res IngestResult
	err = postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		var err error
		res, err = ingest(ctx, tx, p, in, onePart(v), writerOf(p))
		return err
	})
	if err != nil {
		return IngestResult{}, err
	}
	return res, nil
}

// parts is an ingest's files as a sequence of validated parts. A single
// request is one part; a staged upload is read back part by part, so the
// whole extraction is never held in memory at once.
type parts struct {
	n   int
	get func(ctx context.Context, i int) (*validated, error)
}

func onePart(v *validated) parts {
	return parts{n: 1, get: func(context.Context, int) (*validated, error) { return v, nil }}
}

// partSummary is what the ingest needs from every part before it writes:
// the paths it replaces and the keys it keeps, checked for duplicates and
// limits across parts as validate checks them within one.
type partSummary struct {
	paths, keep                                     []string
	files, removed, nodes, edges, externals, redact int
}

func summarize(ctx context.Context, src parts) (partSummary, error) {
	var s partSummary
	seenPath := map[string]bool{}
	keyPath := map[string]string{}
	for i := range src.n {
		v, err := src.get(ctx, i)
		if err != nil {
			return s, err
		}
		for _, p := range v.Removed {
			if p == PlanningPath {
				return s, invalidf("%s is written by the planning rewrite, not an ingest", PlanningPath)
			}
			if seenPath[p] {
				return s, invalidf("path %q is listed more than once", p)
			}
			seenPath[p] = true
			s.paths = append(s.paths, p)
		}
		for _, f := range v.Files {
			if f.Path == PlanningPath {
				return s, invalidf("%s is written by the planning rewrite, not an ingest", PlanningPath)
			}
			if seenPath[f.Path] {
				return s, invalidf("path %q is listed more than once", f.Path)
			}
			seenPath[f.Path] = true
			s.paths = append(s.paths, f.Path)
			for _, n := range f.Nodes {
				if planningKey(n.Key) {
					return s, invalidf("node key %q is a planning node's", n.Key)
				}
				if prev, dup := keyPath[n.Key]; dup {
					return s, invalidf("node key %q is defined in both %q and %q", n.Key, prev, f.Path)
				}
				keyPath[n.Key] = f.Path
				s.keep = append(s.keep, n.Key)
			}
		}
		s.files += len(v.Files)
		s.removed += len(v.Removed)
		s.nodes += v.nodes
		s.edges += v.edges
		s.externals += v.externals
		s.redact += v.redacted
	}
	switch {
	case s.files+s.removed > MaxFiles:
		return s, invalidf("at most %d files per ingest", MaxFiles)
	case s.nodes > MaxNodes || s.edges+s.externals > MaxEdges:
		return s, invalidf("at most %d nodes and %d edges per ingest", MaxNodes, MaxEdges)
	}
	if s.paths == nil {
		s.paths = []string{}
	}
	if s.keep == nil {
		s.keep = []string{}
	}
	return s, nil
}

// writerOf authorizes an ingest by p as a writer of the repo.
func writerOf(p access.Caller) func(access.Repo) error {
	return func(r access.Repo) error { return requireWrite(p, r.ID) }
}

// requireWrite is nil when p may write repo, ErrForbidden when it may only
// read it, and ErrNotFound otherwise.
func requireWrite(p access.Caller, repo uuid.UUID) error {
	switch {
	case repo == uuid.Nil:
		return &access.ValidationError{Msg: "a repo is required"}
	case p.CanWrite(repo):
		return nil
	case p.CanRead(repo):
		return access.ErrForbidden
	}
	return access.ErrNotFound
}

// requireAdmin is requireWrite for administering repo.
func requireAdmin(p access.Caller, repo uuid.UUID) error {
	switch {
	case repo == uuid.Nil:
		return &access.ValidationError{Msg: "a repo is required"}
	case p.CanAdmin(repo):
		return nil
	case p.CanRead(repo):
		return access.ErrForbidden
	}
	return access.ErrNotFound
}

// IngestReference applies a dependency version's graph to the public
// reference tier, whose organization is org, as its service principal p,
// on a pool connected as codeboard_reference
// (docs/decisions/reference-graphs.md). The tier has no members, so no
// role check applies; the database's policies let this role write the
// tier and nothing else.
func (s *Service) IngestReference(ctx context.Context, p uuid.UUID, org uuid.UUID, in IngestInput) (IngestResult, error) {
	v, err := validateRepo(in, DependencyRepoName)
	if err != nil {
		return IngestResult{}, err
	}
	var res IngestResult
	err = postgres.WithTx(ctx, s.pool, p, func(tx postgres.Tx) error {
		var err error
		// A dependency's repo is named by what it is, never by the caller.
		in.OrgID, in.RepoID = org, ReferenceRepoID(org, in.Repo)
		res, err = ingest(ctx, tx, access.Caller{ID: p, Kind: "service"}, in, onePart(v),
			func(r access.Repo) error {
				if r.OrgID != org {
					return access.ErrForbidden
				}
				return nil
			})
		return err
	})
	return res, err
}

// ingest applies hdr's commit from src's parts, once authorize accepts the
// repo. hdr carries the repository, ref, commits, extractor and Full; its
// Files are ignored.
func ingest(ctx context.Context, tx postgres.Tx, p access.Caller, hdr IngestInput, src parts,
	authorize func(access.Repo) error) (IngestResult, error) {
	q := tx.Q
	sum, err := summarize(ctx, src)
	if err != nil {
		return IngestResult{}, err
	}
	v := &validated{IngestInput: hdr}
	sc := access.Repo{ID: v.RepoID, OrgID: v.OrgID, Name: v.Repo}
	if sc.ID == uuid.Nil || sc.OrgID == uuid.Nil {
		return IngestResult{}, invalidf("repo_id and org_id are required")
	}
	if err := authorize(sc); err != nil {
		return IngestResult{}, err
	}

	if err := q.EnsureCodeRepo(ctx, db.EnsureCodeRepoParams{ID: sc.ID, OrgID: sc.OrgID, Name: v.Repo, CreatedBy: p.ID}); err != nil {
		return IngestResult{}, access.MapDBError(err)
	}
	repo, err := q.GetCodeRepo(ctx, sc.ID)
	if err != nil {
		return IngestResult{}, access.MapDBError(err)
	}
	if repo.OrgID != sc.OrgID {
		return IngestResult{}, invalidf("repo %s is in another organization", sc.ID)
	}
	if err := q.EnsureCodeGraph(ctx, db.EnsureCodeGraphParams{
		OrgID: sc.OrgID, RepoID: repo.ID, Ref: v.Ref, CreatedBy: p.ID,
	}); err != nil {
		return IngestResult{}, access.MapDBError(err)
	}
	g, err := q.LockCodeGraph(ctx, db.LockCodeGraphParams{RepoID: repo.ID, Ref: v.Ref})
	if err != nil {
		return IngestResult{}, access.MapDBError(err)
	}
	head := ""
	if g.HeadCommit != nil {
		head = *g.HeadCommit
	}
	if head != v.BaseCommit {
		// With the extractor, so a client finding its commit already
		// ingested can tell whether its own output is what the graph holds.
		return IngestResult{}, &ConflictError{Repo: v.Repo, Ref: v.Ref, ExpectedBase: v.BaseCommit, CurrentHead: head,
			CurrentExtractor: deref(g.Extractor)}
	}
	if cur := deref(g.Extractor); !v.Full && cur != "" && cur != v.Extractor {
		return IngestResult{}, &ConflictError{Repo: v.Repo, Ref: v.Ref, ExpectedBase: v.BaseCommit, CurrentHead: head,
			CurrentExtractor: cur}
	}
	// A graph of this commit built by a newer extractor is not replaced by
	// an older one's: clients on different builds would otherwise take turns
	// rewriting it in full (ExtractorNewer). Clients that know this rule
	// skip; older ones get the conflict and give up after their retries.
	if cur := deref(g.Extractor); v.Full && head != "" && head == v.Commit && ExtractorNewer(cur, v.Extractor) {
		return IngestResult{}, &ConflictError{Repo: v.Repo, Ref: v.Ref, ExpectedBase: v.BaseCommit, CurrentHead: head,
			CurrentExtractor: cur}
	}
	if head == "" && !v.Full {
		return IngestResult{}, invalidf("the first ingest of %s@%s must be a full extraction", v.Repo, v.Ref)
	}

	res := IngestResult{GraphID: g.ID, Repo: v.Repo, Ref: v.Ref, Commit: v.Commit,
		FilesChanged: sum.files, FilesRemoved: sum.removed, FieldsRedacted: sum.redact}

	// Non-nil slices throughout (summarize guarantees it): a nil array is
	// NULL in SQL, and "key = ANY(NULL)" would silently match nothing in
	// the deletes.
	paths, keep := sum.paths, sum.keep

	// The module graph before the ingest, when rules may apply after it:
	// the graph has rules, or the ingest writes the rules file.
	var before *ModuleGraph
	if head != "" {
		if before, err = rulesBaseline(ctx, q, g.ID, paths); err != nil {
			return IngestResult{}, err
		}
	}

	// A graph's first ingest has nothing to compare with.
	var cl *changeLog
	if head != "" {
		if cl, err = newChangeLog(ctx, tx, g.ID, v.Full, sum, src); err != nil {
			return IngestResult{}, err
		}
	}

	if v.Full {
		_, err = q.DeleteCodeEdgesOfGraphForIngest(ctx, g.ID)
		if err == nil {
			_, err = q.DeleteCodeExternalRefsOfGraph(ctx, g.ID)
		}
	} else {
		_, err = q.DeleteCodeEdgesByOrigin(ctx, db.DeleteCodeEdgesByOriginParams{GraphID: g.ID, Paths: paths})
		if err == nil {
			_, err = q.DeleteCodeExternalRefsByOrigin(ctx, db.DeleteCodeExternalRefsByOriginParams{GraphID: g.ID, Paths: paths})
		}
	}
	if err != nil {
		return IngestResult{}, access.MapDBError(err)
	}

	// Every part's nodes before any part's edges, so an edge into a later
	// part resolves.
	for i := range src.n {
		part, err := src.get(ctx, i)
		if err != nil {
			return IngestResult{}, err
		}
		if err := upsertNodes(ctx, q, sc.OrgID, sc.ID, g.ID, part, cl); err != nil {
			return IngestResult{}, err
		}
	}
	res.NodesWritten = sum.nodes

	if v.Full {
		res.NodesDeleted, err = q.DeleteCodeNodesNotInForIngest(ctx, db.DeleteCodeNodesNotInForIngestParams{GraphID: g.ID, Keep: keep})
	} else {
		res.NodesDeleted, err = q.DeleteStaleCodeNodes(ctx, db.DeleteStaleCodeNodesParams{GraphID: g.ID, Paths: paths, Keep: keep})
	}
	if err != nil {
		return IngestResult{}, access.MapDBError(err)
	}

	for i := range src.n {
		part, err := src.get(ctx, i)
		if err != nil {
			return IngestResult{}, err
		}
		written, unresolved, err := insertEdges(ctx, q, sc.OrgID, sc.ID, g.ID, part, cl)
		if err != nil {
			return IngestResult{}, err
		}
		res.EdgesWritten += written
		res.EdgesUnresolved += unresolved
		ext, err := insertExternalRefs(ctx, q, sc.OrgID, sc.ID, g.ID, part)
		if err != nil {
			return IngestResult{}, err
		}
		res.ExternalRefsWritten += ext
	}

	if before != nil {
		if res.RulesIntroduced, err = rulesIntroduced(ctx, q, g.ID, *before); err != nil {
			return IngestResult{}, err
		}
	}

	commit, extractor := v.Commit, v.Extractor
	res.StateVersion, err = q.AdvanceCodeGraph(ctx, db.AdvanceCodeGraphParams{HeadCommit: &commit, Extractor: &extractor, ID: g.ID})
	if err != nil {
		return IngestResult{}, access.MapDBError(err)
	}
	// Outbox: the embedding worker brings the graph's symbol vectors up to
	// this version (docs/decisions/code-embeddings.md).
	if err := q.EnqueueCodeEmbedJobs(ctx, db.EnqueueCodeEmbedJobsParams{
		OrgID: sc.OrgID, GraphID: g.ID, StateVersion: res.StateVersion}); err != nil {
		return IngestResult{}, access.MapDBError(err)
	}
	var base *string
	if v.BaseCommit != "" {
		b := v.BaseCommit
		base = &b
	}
	cp := db.InsertCodeGraphCommitParams{
		OrgID: sc.OrgID, RepoID: sc.ID, GraphID: g.ID, CommitSha: v.Commit, BaseCommit: base, FullExtract: v.Full,
		FilesChanged: int32(res.FilesChanged), FilesRemoved: int32(res.FilesRemoved), // #nosec G115 -- validate caps an ingest at MaxFiles files
		NodesWritten: int32(res.NodesWritten), EdgesWritten: int32(res.EdgesWritten), // #nosec G115 -- validate caps an ingest at MaxNodes nodes and MaxEdges edges
		Extractor: v.Extractor, Attribution: access.AttributionJSON(ctx), IngestedBy: p.ID,
		StateVersion: &res.StateVersion,
	}
	if cl != nil {
		n := cl.counts
		cp.NodesAdded, cp.NodesRemoved, cp.NodesChanged = &n.nodesAdded, &n.nodesRemoved, &n.nodesChanged
		cp.EdgesAdded, cp.EdgesRemoved = &n.edgesAdded, &n.edgesRemoved
		cp.ChangesTruncated = cl.truncated
	}
	commitID, err := q.InsertCodeGraphCommit(ctx, cp)
	if err != nil {
		return IngestResult{}, access.MapDBError(err)
	}
	if cl != nil {
		if err := cl.write(ctx, q, commitID, sc.OrgID, sc.ID, g.ID); err != nil {
			return IngestResult{}, err
		}
	}
	return res, nil
}

func upsertNodes(ctx context.Context, q *db.Queries, org, repo, graph uuid.UUID, v *validated, cl *changeLog) error {
	_, err := upsertNodesCounted(ctx, q, org, repo, graph, v, cl)
	return err
}

// upsertNodesCounted is upsertNodes, counting the nodes it wrote: a node
// whose content is the same isn't written.
func upsertNodesCounted(ctx context.Context, q *db.Queries, org, repo, graph uuid.UUID, v *validated, cl *changeLog) (int64, error) {
	var written int64
	var b db.UpsertCodeNodesParams
	reset := func() {
		b = db.UpsertCodeNodesParams{OrgID: org, RepoID: repo, GraphID: graph}
	}
	flush := func() error {
		if len(b.Keys) == 0 {
			return nil
		}
		n, err := q.UpsertCodeNodes(ctx, b)
		if err != nil {
			return access.MapDBError(err)
		}
		written += n
		reset()
		return nil
	}
	reset()
	for _, f := range v.Files {
		for _, n := range f.Nodes {
			if cl != nil {
				cl.node(f.Path, n)
			}
			b.Keys = append(b.Keys, n.Key)
			b.Kinds = append(b.Kinds, n.Kind)
			b.Names = append(b.Names, n.Name)
			b.QualifiedNames = append(b.QualifiedNames, n.QualifiedName)
			b.FilePaths = append(b.FilePaths, f.Path)
			b.Languages = append(b.Languages, f.Language)
			b.StartLines = append(b.StartLines, int32Of(n.StartLine))
			b.EndLines = append(b.EndLines, int32Of(n.EndLine))
			b.Signatures = append(b.Signatures, n.Signature)
			b.Summaries = append(b.Summaries, n.Summary)
			b.Attrs = append(b.Attrs, v.attrs[n.Key])
			if len(b.Keys) == batchSize {
				if err := flush(); err != nil {
					return 0, err
				}
			}
		}
	}
	err := flush()
	return written, err
}

// insertEdges resolves edge endpoints to node ids and writes the edges,
// telling cl (when set) each edge inserted. It returns the rows written and
// the number of edges dropped because their target key does not exist in
// the graph.
func insertEdges(ctx context.Context, q *db.Queries, org, repo, graph uuid.UUID, v *validated, cl *changeLog) (written int64, unresolved int, err error) {
	if v.edges == 0 {
		return 0, 0, nil
	}
	want := map[string]bool{}
	for _, f := range v.Files {
		for _, e := range f.Edges {
			want[e.Src], want[e.Dst] = true, true
		}
	}
	ids := make(map[string]uuid.UUID, len(want))
	keys := make([]string, 0, batchSize)
	lookup := func() error {
		if len(keys) == 0 {
			return nil
		}
		rows, err := q.CodeNodeIDsByKey(ctx, db.CodeNodeIDsByKeyParams{GraphID: graph, Keys: keys})
		if err != nil {
			return access.MapDBError(err)
		}
		for _, r := range rows {
			ids[r.Key] = r.ID
		}
		keys = keys[:0]
		return nil
	}
	for k := range want {
		keys = append(keys, k)
		if len(keys) == batchSize {
			if err := lookup(); err != nil {
				return 0, 0, err
			}
		}
	}
	if err := lookup(); err != nil {
		return 0, 0, err
	}
	var keyOf map[uuid.UUID]string
	if cl != nil {
		keyOf = make(map[uuid.UUID]string, len(ids))
		for k, id := range ids {
			keyOf[id] = k
		}
	}

	var b db.InsertCodeEdgesParams
	reset := func() { b = db.InsertCodeEdgesParams{OrgID: org, RepoID: repo, GraphID: graph} }
	flush := func() error {
		if len(b.Srcs) == 0 {
			return nil
		}
		rows, err := q.InsertCodeEdges(ctx, b)
		if err != nil {
			return access.MapDBError(err)
		}
		written += int64(len(rows))
		if cl != nil {
			for _, r := range rows {
				cl.edge(keyOf[r.Src], r.Kind, keyOf[r.Dst], r.OriginPath, r.Provenance, r.Line)
			}
		}
		reset()
		return nil
	}
	reset()
	for _, f := range v.Files {
		for _, e := range f.Edges {
			src, okSrc := ids[e.Src]
			dst, okDst := ids[e.Dst]
			// Nothing an ingest writes points into the planning file.
			if !okSrc || !okDst || planningKey(e.Dst) {
				unresolved++
				continue
			}
			b.Srcs = append(b.Srcs, src)
			b.Dsts = append(b.Dsts, dst)
			b.Kinds = append(b.Kinds, e.Kind)
			b.Provenances = append(b.Provenances, e.Provenance)
			b.Confidences = append(b.Confidences, int16(e.Confidence)) // #nosec G115 -- validate keeps a confidence within 0-100
			b.OriginPaths = append(b.OriginPaths, f.Path)
			b.Lines = append(b.Lines, int32Of(e.Line))
			if len(b.Srcs) == batchSize {
				if err := flush(); err != nil {
					return 0, 0, err
				}
			}
		}
	}
	return written, unresolved, flush()
}

// insertExternalRefs writes v's external references, resolving their
// sources to node ids (every source is a node of its own file, so all
// resolve once the part's nodes are written).
func insertExternalRefs(ctx context.Context, q *db.Queries, org, repo, graph uuid.UUID, v *validated) (int64, error) {
	if v.externals == 0 {
		return 0, nil
	}
	ids := map[string]uuid.UUID{}
	keys := make([]string, 0, batchSize)
	lookup := func() error {
		if len(keys) == 0 {
			return nil
		}
		rows, err := q.CodeNodeIDsByKey(ctx, db.CodeNodeIDsByKeyParams{GraphID: graph, Keys: keys})
		if err != nil {
			return access.MapDBError(err)
		}
		for _, r := range rows {
			ids[r.Key] = r.ID
		}
		keys = keys[:0]
		return nil
	}
	queue := func(k string) error {
		if _, seen := ids[k]; seen || k == "" {
			return nil
		}
		ids[k] = uuid.Nil // queued
		keys = append(keys, k)
		if len(keys) == batchSize {
			return lookup()
		}
		return nil
	}
	for _, f := range v.Files {
		for _, x := range f.ExternalRefs {
			if err := queue(x.Src); err != nil {
				return 0, err
			}
			if err := queue(x.Bound); err != nil {
				return 0, err
			}
		}
	}
	if err := lookup(); err != nil {
		return 0, err
	}

	var written int64
	var b db.InsertCodeExternalRefsParams
	reset := func() { b = db.InsertCodeExternalRefsParams{OrgID: org, RepoID: repo, GraphID: graph} }
	flush := func() error {
		if len(b.Srcs) == 0 {
			return nil
		}
		n, err := q.InsertCodeExternalRefs(ctx, b)
		if err != nil {
			return access.MapDBError(err)
		}
		written += n
		reset()
		return nil
	}
	reset()
	for _, f := range v.Files {
		for _, x := range f.ExternalRefs {
			src := ids[x.Src]
			if src == uuid.Nil {
				continue
			}
			var bound uuid.UUID
			if x.Bound != "" {
				if bound = ids[x.Bound]; bound == uuid.Nil {
					continue // the bound function is not in the graph
				}
			}
			b.Bounds = append(b.Bounds, bound)
			b.Srcs = append(b.Srcs, src)
			b.Kinds = append(b.Kinds, x.Kind)
			b.Ecosystems = append(b.Ecosystems, x.Ecosystem)
			b.Packages = append(b.Packages, x.Package)
			b.Versions = append(b.Versions, x.Version)
			b.TargetKeys = append(b.TargetKeys, x.Target)
			b.OriginPaths = append(b.OriginPaths, f.Path)
			b.Lines = append(b.Lines, int32Of(x.Line))
			if len(b.Srcs) == batchSize {
				if err := flush(); err != nil {
					return 0, err
				}
			}
		}
	}
	return written, flush()
}
