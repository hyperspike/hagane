package codegraph

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"vouchersecurity.com/codeboard/internal/memory"
	"vouchersecurity.com/codeboard/internal/postgres"
	"vouchersecurity.com/codeboard/internal/postgres/db"
)

// Service reads and writes code graphs as the app role, under RLS.
type Service struct {
	pool *pgxpool.Pool
	mem  *memory.Service
	// Semantic enables SearchNodes; the zero value disables it.
	Semantic Semantic
}

// NewService returns a code graph service on the app pool. mem records
// refused actions in the audit log, as memory operations do.
func NewService(pool *pgxpool.Pool, mem *memory.Service) *Service {
	return &Service{pool: pool, mem: mem}
}

// Ingest applies one commit's extraction to the graph of in.Repo at in.Ref,
// creating the repository and graph on first use. In one transaction it:
//
//  1. requires writer on the owning scope (hidden scopes are ErrNotFound);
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
//     for each enabled model, and logs and audits the ingest.
//
// With in.Full, steps 3 and 5 apply to the whole graph.
func (s *Service) Ingest(ctx context.Context, p memory.Principal, in IngestInput) (IngestResult, error) {
	v, err := validate(in)
	if err != nil {
		return IngestResult{}, err
	}
	var res IngestResult
	err = postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		var err error
		res, err = ingest(ctx, tx, p, v)
		return err
	})
	if err != nil {
		if s.mem != nil {
			s.mem.AuditDenial(ctx, p, "code_graph.ingest", "scope", in.Scope, err)
		}
		return IngestResult{}, err
	}
	return res, nil
}

func ingest(ctx context.Context, tx postgres.Tx, p memory.Principal, v *validated) (IngestResult, error) {
	q := tx.Q
	sc, err := memory.ResolveScopeTx(ctx, q, v.Scope)
	if err != nil {
		return IngestResult{}, err
	}
	if err := memory.RequireRoleTx(ctx, q, p, sc.ID, memory.RoleWriter); err != nil {
		if errors.Is(err, memory.ErrInherited) {
			// Graphs, like memories, are written only in their own scope.
			return IngestResult{}, memory.ErrForbidden
		}
		return IngestResult{}, err
	}

	if err := q.EnsureCodeRepo(ctx, db.EnsureCodeRepoParams{OrgID: sc.OrgID, ScopeID: sc.ID, Name: v.Repo, CreatedBy: p.ID}); err != nil {
		return IngestResult{}, memory.MapDBError(err)
	}
	repo, err := q.GetCodeRepo(ctx, db.GetCodeRepoParams{ScopeID: sc.ID, Name: v.Repo})
	if err != nil {
		return IngestResult{}, memory.MapDBError(err)
	}
	if err := q.EnsureCodeGraph(ctx, db.EnsureCodeGraphParams{
		OrgID: sc.OrgID, ScopeID: sc.ID, RepoID: repo.ID, Ref: v.Ref, CreatedBy: p.ID,
	}); err != nil {
		return IngestResult{}, memory.MapDBError(err)
	}
	g, err := q.LockCodeGraph(ctx, db.LockCodeGraphParams{RepoID: repo.ID, Ref: v.Ref})
	if err != nil {
		return IngestResult{}, memory.MapDBError(err)
	}
	head := ""
	if g.HeadCommit != nil {
		head = *g.HeadCommit
	}
	if head != v.BaseCommit {
		return IngestResult{}, &ConflictError{Repo: v.Repo, Ref: v.Ref, ExpectedBase: v.BaseCommit, CurrentHead: head}
	}
	if cur := deref(g.Extractor); !v.Full && cur != "" && cur != v.Extractor {
		return IngestResult{}, &ConflictError{Repo: v.Repo, Ref: v.Ref, ExpectedBase: v.BaseCommit, CurrentHead: head,
			CurrentExtractor: cur}
	}
	if head == "" && !v.Full {
		return IngestResult{}, invalidf("the first ingest of %s@%s must be a full extraction", v.Repo, v.Ref)
	}

	res := IngestResult{GraphID: g.ID, Repo: v.Repo, Ref: v.Ref, Commit: v.Commit,
		FilesChanged: len(v.Files), FilesRemoved: len(v.Removed), FieldsRedacted: v.redacted}

	// Non-nil slices throughout: a nil array is NULL in SQL, and
	// "key = ANY(NULL)" would silently match nothing in the deletes.
	paths := make([]string, 0, len(v.Files)+len(v.Removed))
	for _, f := range v.Files {
		paths = append(paths, f.Path)
	}
	paths = append(paths, v.Removed...)
	keep := make([]string, 0, v.nodes)
	for _, f := range v.Files {
		for _, n := range f.Nodes {
			keep = append(keep, n.Key)
		}
	}

	if v.Full {
		_, err = q.DeleteCodeEdgesOfGraph(ctx, g.ID)
	} else {
		_, err = q.DeleteCodeEdgesByOrigin(ctx, db.DeleteCodeEdgesByOriginParams{GraphID: g.ID, Paths: paths})
	}
	if err != nil {
		return IngestResult{}, memory.MapDBError(err)
	}

	if err := upsertNodes(ctx, q, sc.OrgID, sc.ID, g.ID, v); err != nil {
		return IngestResult{}, err
	}
	res.NodesWritten = v.nodes

	if v.Full {
		res.NodesDeleted, err = q.DeleteCodeNodesNotIn(ctx, db.DeleteCodeNodesNotInParams{GraphID: g.ID, Keep: keep})
	} else {
		res.NodesDeleted, err = q.DeleteStaleCodeNodes(ctx, db.DeleteStaleCodeNodesParams{GraphID: g.ID, Paths: paths, Keep: keep})
	}
	if err != nil {
		return IngestResult{}, memory.MapDBError(err)
	}

	res.EdgesWritten, res.EdgesUnresolved, err = insertEdges(ctx, q, sc.OrgID, sc.ID, g.ID, v)
	if err != nil {
		return IngestResult{}, err
	}

	commit, extractor := v.Commit, v.Extractor
	res.StateVersion, err = q.AdvanceCodeGraph(ctx, db.AdvanceCodeGraphParams{HeadCommit: &commit, Extractor: &extractor, ID: g.ID})
	if err != nil {
		return IngestResult{}, memory.MapDBError(err)
	}
	// Outbox: the embedding worker brings the graph's symbol vectors up to
	// this version (docs/decisions/code-embeddings.md).
	if err := q.EnqueueCodeEmbedJobs(ctx, db.EnqueueCodeEmbedJobsParams{
		OrgID: sc.OrgID, GraphID: g.ID, StateVersion: res.StateVersion}); err != nil {
		return IngestResult{}, memory.MapDBError(err)
	}
	var base *string
	if v.BaseCommit != "" {
		b := v.BaseCommit
		base = &b
	}
	if err := q.InsertCodeGraphCommit(ctx, db.InsertCodeGraphCommitParams{
		OrgID: sc.OrgID, ScopeID: sc.ID, GraphID: g.ID, CommitSha: v.Commit, BaseCommit: base, FullExtract: v.Full,
		FilesChanged: int32(res.FilesChanged), FilesRemoved: int32(res.FilesRemoved),
		NodesWritten: int32(res.NodesWritten), EdgesWritten: int32(res.EdgesWritten),
		Extractor: v.Extractor, Attribution: memory.AttributionJSON(ctx), IngestedBy: p.ID,
	}); err != nil {
		return IngestResult{}, memory.MapDBError(err)
	}
	scopeID := sc.ID
	return res, memory.AuditTx(ctx, tx, sc.OrgID, p.ID, "code_graph.ingest", "code_graph", g.ID.String(), &scopeID,
		map[string]any{
			"repo": v.Repo, "ref": v.Ref, "commit": v.Commit, "full": v.Full, "state_version": res.StateVersion,
			"files_changed": res.FilesChanged, "files_removed": res.FilesRemoved, "nodes_written": res.NodesWritten,
			"nodes_deleted": res.NodesDeleted, "edges_written": res.EdgesWritten,
			"edges_unresolved": res.EdgesUnresolved, "fields_redacted": res.FieldsRedacted,
		})
}

func upsertNodes(ctx context.Context, q *db.Queries, org, scope, graph uuid.UUID, v *validated) error {
	var b db.UpsertCodeNodesParams
	reset := func() {
		b = db.UpsertCodeNodesParams{OrgID: org, ScopeID: scope, GraphID: graph}
	}
	flush := func() error {
		if len(b.Keys) == 0 {
			return nil
		}
		if err := q.UpsertCodeNodes(ctx, b); err != nil {
			return memory.MapDBError(err)
		}
		reset()
		return nil
	}
	reset()
	for _, f := range v.Files {
		for _, n := range f.Nodes {
			b.Keys = append(b.Keys, n.Key)
			b.Kinds = append(b.Kinds, n.Kind)
			b.Names = append(b.Names, n.Name)
			b.QualifiedNames = append(b.QualifiedNames, n.QualifiedName)
			b.FilePaths = append(b.FilePaths, f.Path)
			b.Languages = append(b.Languages, f.Language)
			b.StartLines = append(b.StartLines, int32(n.StartLine))
			b.EndLines = append(b.EndLines, int32(n.EndLine))
			b.Signatures = append(b.Signatures, n.Signature)
			b.Summaries = append(b.Summaries, n.Summary)
			b.Attrs = append(b.Attrs, v.attrs[n.Key])
			if len(b.Keys) == batchSize {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	return flush()
}

// insertEdges resolves edge endpoints to node ids and writes the edges. It
// returns the rows written and the number of edges dropped because their
// target key does not exist in the graph.
func insertEdges(ctx context.Context, q *db.Queries, org, scope, graph uuid.UUID, v *validated) (written int64, unresolved int, err error) {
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
			return memory.MapDBError(err)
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

	var b db.InsertCodeEdgesParams
	reset := func() { b = db.InsertCodeEdgesParams{OrgID: org, ScopeID: scope, GraphID: graph} }
	flush := func() error {
		if len(b.Srcs) == 0 {
			return nil
		}
		n, err := q.InsertCodeEdges(ctx, b)
		if err != nil {
			return memory.MapDBError(err)
		}
		written += n
		reset()
		return nil
	}
	reset()
	for _, f := range v.Files {
		for _, e := range f.Edges {
			src, okSrc := ids[e.Src]
			dst, okDst := ids[e.Dst]
			if !okSrc || !okDst {
				unresolved++
				continue
			}
			b.Srcs = append(b.Srcs, src)
			b.Dsts = append(b.Dsts, dst)
			b.Kinds = append(b.Kinds, e.Kind)
			b.Provenances = append(b.Provenances, e.Provenance)
			b.Confidences = append(b.Confidences, int16(e.Confidence))
			b.OriginPaths = append(b.OriginPaths, f.Path)
			b.Lines = append(b.Lines, int32(e.Line))
			if len(b.Srcs) == batchSize {
				if err := flush(); err != nil {
					return 0, 0, err
				}
			}
		}
	}
	return written, unresolved, flush()
}
