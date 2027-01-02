package codegraph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph/lookup"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Read-side limits. Results go to agents, so they stay small.
const (
	DefaultLimit     = 20
	MaxLimit         = 200
	DefaultDepth     = 2
	MaxDepth         = 6
	MaxPathDepth     = 12
	maxSummaryInList = 240
)

// DependencyKinds are the edge kinds that make one node depend on another;
// Affected follows them backwards.
var DependencyKinds = []string{"calls", "invokes", "indirect_call", "imports", "imports_deferred", "imports_from", "inherits", "mixes_in", "references",
	"re_exports", "tests", "generated_from", "middleware"}

// GraphRef selects a graph. Repo may be empty when the scope has exactly one
// repository; Ref may be empty when the repository has one graph, or a
// "main" or "master" graph.
type GraphRef struct {
	// RepoID is the Hagane repo; Ref its branch, or empty for its only
	// graph or its default branch.
	RepoID uuid.UUID
	Ref    string
	// Dependency, instead of the others, names a dependency version's
	// graph in the reference tier: "go:github.com/spf13/cobra@v1.8.1"
	// (dependencygraph.go).
	Dependency string
}

// Graph describes one repository branch graph.
type Graph struct {
	ID           uuid.UUID `json:"id"`
	Repo         string    `json:"repo"`
	Ref          string    `json:"ref"`
	HeadCommit   string    `json:"head_commit,omitempty"`
	Extractor    string    `json:"extractor,omitempty"`
	StateVersion int64     `json:"state_version"`
	// AnalyticsPending means the latest ingest has not been processed by
	// the graph worker yet: degrees may lag and traversal may be slower.
	AnalyticsPending bool      `json:"analytics_pending,omitempty"`
	UpdatedAt        time.Time `json:"updated_at"`
	// FetchDependencies says the reference worker fetches the graphs of the
	// dependencies the repository uses (a setting of the repository, so
	// the same on each of its branches; repo.go).
	FetchDependencies bool `json:"fetch_dependencies,omitempty"`
	// Dependency is set on a dependency version's graph in the reference
	// tier ("go:github.com/spf13/cobra@v1.8.1"); ThirdParty says its names,
	// signatures and doc comments come from the dependency's authors.
	Dependency string `json:"dependency,omitempty"`
	ThirdParty bool   `json:"third_party,omitempty"`
	// repo owns the graph (unexported: not part of results); reference
	// marks a graph of the reference tier.
	repo      access.Repo
	reference bool
}

// NodeView is a node as tools report it.
type NodeView struct {
	Key           string `json:"key"`
	Kind          string `json:"kind"`
	Name          string `json:"name"`
	QualifiedName string `json:"qualified_name,omitempty"`
	File          string `json:"file"`
	Language      string `json:"language,omitempty"`
	StartLine     int    `json:"start_line,omitempty"`
	EndLine       int    `json:"end_line,omitempty"`
	Signature     string `json:"signature,omitempty"`
	Summary       string `json:"summary,omitempty"`
	Degree        int    `json:"degree"`
	// HubScore is the node's PageRank over dependency edges, 1 for the
	// average node (hubscore.go); absent until the worker scores the graph.
	HubScore  *float32 `json:"hub_score,omitempty"`
	Community *int     `json:"community,omitempty"`
	// Depth is the distance from the query's start node, where relevant.
	Depth *int `json:"depth,omitempty"`
	// Similarity is set only on approximate matches, in [0, 1]: for trigram
	// matches the best pg_trgm word_similarity of the query against the
	// node's name or qualified name; for semantic matches (SearchNodes) the
	// cosine similarity of the query and node embeddings.
	Similarity *float32 `json:"similarity,omitempty"`
	// Test is set on test declarations (tests.go).
	Test *TestInfo `json:"test,omitempty"`
	// UnlinkedCalls, on a declaration, counts calls naming it that the
	// extractor could not link to one target: its incoming calls may be
	// incomplete. UnresolvedCalls, on a file, counts its calls whose
	// target is unknown (AttrUnlinkedCalls, AttrUnresolvedCalls).
	UnlinkedCalls   int `json:"unlinked_calls,omitempty"`
	UnresolvedCalls int `json:"unresolved_calls,omitempty"`
	// UnresolvedImports, on a file, counts its relative imports that
	// matched no file (AttrUnresolvedImports).
	UnresolvedImports int `json:"unresolved_imports,omitempty"`
	// Complexity and Nesting, on a function or method, are its cyclomatic
	// complexity and deepest nesting of control structures
	// (AttrComplexity, AttrNesting); 0 when its code is straight-line.
	Complexity int `json:"complexity,omitempty"`
	Nesting    int `json:"nesting,omitempty"`
	// Source is the node's stored text, when the caller asked for it
	// (NodeSources).
	Source *SourceText `json:"source,omitempty"`
	// Position is the node's place in the stored layout (layout.go); only
	// exports set it.
	Position *Position `json:"position,omitempty"`
}

// Position is a point of the stored layout, in units of the ideal edge
// length.
type Position struct {
	X float32 `json:"x"`
	Y float32 `json:"y"`
}

// EdgeView is an edge between two nodes, by key.
type EdgeView struct {
	Src        string `json:"src"`
	Dst        string `json:"dst"`
	Kind       string `json:"kind"`
	Provenance string `json:"provenance"`
	Confidence int    `json:"confidence"`
	File       string `json:"file"`
	Line       int    `json:"line,omitempty"`
}

// Neighbor is one edge from or to a node, with the node at the other end.
type Neighbor struct {
	Direction  string   `json:"direction"` // out | in
	Kind       string   `json:"edge_kind"`
	Provenance string   `json:"provenance"`
	Confidence int      `json:"confidence"`
	Line       int      `json:"line,omitempty"`
	Node       NodeView `json:"node"`
}

// AmbiguousError means a node selector matched several nodes by name.
type AmbiguousError struct {
	Selector   string
	Candidates []NodeView
}

func (e *AmbiguousError) Error() string {
	keys := make([]string, 0, len(e.Candidates))
	for _, c := range e.Candidates {
		keys = append(keys, c.Key)
	}
	return fmt.Sprintf("%q matches several nodes; pass one of these keys: %s", e.Selector, strings.Join(keys, ", "))
}

// read runs fn in a read-only snapshot as p and resolves the graph first.
func (s *Service) read(ctx context.Context, p access.Caller, ref GraphRef, fn func(q *db.Queries, tx pgx.Tx, g Graph) error) (Graph, error) {
	var g Graph
	limit := s.queryTimeout()
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	pool := s.pool
	if ref.Dependency != "" && s.DependencyPool != nil {
		pool = s.DependencyPool
	}
	err := postgres.WithActorReadTx(ctx, pool, p.Actor(), func(tx postgres.Tx) error {
		if limit > 0 {
			// The context bounds the whole read (pgx cancels the running
			// query when it ends); these bound each statement in the
			// server, and pgGraph's own work, should the cancel not
			// arrive. Grep lowers statement_timeout further.
			ms := fmt.Sprint(limit.Milliseconds())
			if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true), set_config('graph.operation_timeout_ms', $1, true)`, ms); err != nil {
				return err
			}
		}
		var err error
		rctx, sp := span(ctx, "graph.resolve_graph")
		g, err = resolveGraph(rctx, tx.Q, ref)
		sp.End()
		if err != nil {
			return err
		}
		return fn(tx.Q, tx.Tx, g)
	})
	switch {
	case limit > 0 && isTimeout(ctx, err):
		err = fmt.Errorf("%w (%s): narrow the question, with a smaller depth, fewer edge kinds or a lower limit", ErrQueryTimeout, limit)
	case isBusy(err):
		err = fmt.Errorf("%w: %w", ErrGraphBusy, err)
	}
	return g, err
}

// Version is ref's graph, resolved as a read would, and nothing more:
// what a cached read is keyed by. The node and edge columns the heavy
// reads use (degrees, communities, hub scores, layouts, imports) change
// only with an ingest, which raises StateVersion and sets
// AnalyticsPending, and with the analytics the ingest asked for, which
// clear it. A planning rewrite leaves them be: the worker computes none
// of them for the planning file (migration 00069).
func (s *Service) Version(ctx context.Context, p access.Caller, ref GraphRef) (Graph, error) {
	return s.read(ctx, p, ref, func(*db.Queries, pgx.Tx, Graph) error { return nil })
}

// DefaultQueryTimeout bounds one graph read when Service.QueryTimeout is
// zero. On 2026-12-01 a graph_path that found no path and a graph_affected
// on a hub each kept a database backend busy for about 30 minutes after
// the agent had given up, because nothing bounded them in the server.
const DefaultQueryTimeout = 60 * time.Second

// ErrQueryTimeout is a graph read that ran past its time limit.
var ErrQueryTimeout = errors.New("graph query took too long")

// ErrGraphBusy is a graph read pgGraph refused while it maintains the
// projection (graph.maintenance, after an ingest): worth retrying shortly.
var ErrGraphBusy = errors.New("the code graph is being updated; try again in a minute")

func (s *Service) queryTimeout() time.Duration {
	if s.QueryTimeout == 0 {
		return DefaultQueryTimeout
	}
	return s.QueryTimeout
}

// isTimeout reports whether err is a read stopped by its time limit: the
// context's deadline or the server's statement_timeout (57014).
func isTimeout(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "57014"
}

// isBusy reports whether pgGraph refused a query because maintenance or a
// source transaction holds the projection (55P03, lock_not_available).
func isBusy(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55P03"
}

// ListGraphs lists a repo's branch graphs.
func (s *Service) ListGraphs(ctx context.Context, p access.Caller, repo uuid.UUID) ([]Graph, error) {
	if !p.CanRead(repo) {
		return nil, access.ErrNotFound
	}
	var out []Graph
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		rows, err := tx.Q.ListCodeGraphsInRepo(ctx, repo)
		for _, r := range rows {
			out = append(out, graphView(r))
		}
		return err
	})
	return out, err
}

func graphView(r db.ListCodeGraphsInRepoRow) Graph {
	return Graph{ID: r.ID, Repo: r.Repo, Ref: r.Ref, HeadCommit: deref(r.HeadCommit), Extractor: deref(r.Extractor),
		StateVersion: r.StateVersion, AnalyticsPending: r.AnalyticsDue, UpdatedAt: r.UpdatedAt,
		FetchDependencies: r.FetchDependencies}
}

// ErrNoGraph is a repo or branch with no graph the caller can read: none
// was built, or the repo isn't the caller's to read. It is an
// access.ErrNotFound, so callers that don't tell the two apart needn't.
var ErrNoGraph = fmt.Errorf("no code graph: %w", access.ErrNotFound)

// resolveGraph finds ref's graph as the caller sees it: a repo it cannot
// read has none (ErrNoGraph).
func resolveGraph(ctx context.Context, q *db.Queries, ref GraphRef) (Graph, error) {
	if ref.Dependency != "" {
		return resolveDependencyGraph(ctx, q, ref.Dependency)
	}
	r, err := q.GetCodeRepo(ctx, ref.RepoID)
	if err != nil {
		if err = access.MapDBError(err); errors.Is(err, access.ErrNotFound) {
			err = ErrNoGraph
		}
		return Graph{}, err
	}
	repo := access.Repo{ID: r.ID, OrgID: r.OrgID, Name: r.Name}
	rows, err := q.ListCodeGraphsInRepo(ctx, repo.ID)
	if err != nil {
		return Graph{}, err
	}
	var cands []db.ListCodeGraphsInRepoRow
	for _, r := range rows {
		if ref.Ref == "" || r.Ref == ref.Ref {
			cands = append(cands, r)
		}
	}
	if len(cands) > 1 && ref.Ref == "" {
		// Prefer the default branch.
		for _, def := range []string{"main", "master"} {
			for _, c := range cands {
				if c.Ref == def {
					return withRepo(graphView(c), repo), nil
				}
			}
		}
	}
	switch len(cands) {
	case 0:
		return Graph{}, ErrNoGraph
	case 1:
		return withRepo(graphView(cands[0]), repo), nil
	}
	names := make([]string, 0, len(cands))
	for _, c := range cands {
		names = append(names, c.Ref)
	}
	return Graph{}, invalidf("several branch graphs; name a ref (one of %s)", strings.Join(names, ", "))
}

func withRepo(g Graph, r access.Repo) Graph {
	g.repo = r
	return g
}

// resolveNode finds a node by exact key, else by exact name.
func resolveNode(ctx context.Context, q *db.Queries, graph uuid.UUID, sel string) (db.CodeNode, error) {
	n, _, err := resolveNodeTier(ctx, q, graph, sel)
	return n, err
}

// resolveNodeTier is resolveNode, also saying how sel matched: key, exact
// (an unambiguous name), none or ambiguous.
func resolveNodeTier(ctx context.Context, q *db.Queries, graph uuid.UUID, sel string) (n db.CodeNode, tier string, err error) {
	ctx, sp := span(ctx, "graph.resolve_node")
	defer func() {
		switch {
		case errors.Is(err, access.ErrNotFound):
			tier = "none"
		case errors.As(err, new(*AmbiguousError)):
			tier = "ambiguous"
		}
		sp.SetAttributes(attribute.String("codeboard.lookup.tier", tier))
		sp.End()
	}()
	n, err = resolveNodeOnce(ctx, q, graph, sel)
	if err == nil {
		tier = "exact"
		if n.Key == strings.TrimSpace(sel) {
			tier = "key"
		}
	}
	return n, tier, err
}

func resolveNodeOnce(ctx context.Context, q *db.Queries, graph uuid.UUID, sel string) (db.CodeNode, error) {
	sel = strings.TrimSpace(sel)
	if sel == "" {
		return db.CodeNode{}, invalidf("node is required (a key or a name)")
	}
	n, err := q.GetCodeNodeByKey(ctx, db.GetCodeNodeByKeyParams{GraphID: graph, Key: sel})
	if err == nil {
		return n, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return db.CodeNode{}, err
	}
	lower := strings.ToLower(sel)
	rows, err := q.FindCodeNodes(ctx, db.FindCodeNodesParams{GraphID: graph, Exact: lower, Prefix: likePrefix(lower),
		Pattern: likePrefix(lower), Kinds: []string{}, MaxRows: 11})
	if err != nil {
		return db.CodeNode{}, err
	}
	var exact []db.CodeNode
	for _, r := range rows {
		if r.MatchRank == 0 {
			exact = append(exact, r.CodeNode)
		}
	}
	switch len(exact) {
	case 0:
		return db.CodeNode{}, access.ErrNotFound
	case 1:
		return exact[0], nil
	}
	amb := &AmbiguousError{Selector: sel}
	for _, n := range exact {
		amb.Candidates = append(amb.Candidates, nodeView(n, true))
	}
	return db.CodeNode{}, amb
}

// FindNodes searches node names, qualified names and keys: exact, then
// prefix, then substring matches. When none match and the query is long
// enough, it falls back to approximate (trigram) matches, which carry a
// Similarity. pathPrefix, when set, keeps nodes in files under it: a
// common name ("run") found where the caller is working.
func (s *Service) FindNodes(ctx context.Context, p access.Caller, ref GraphRef, query string, kinds []string, pathPrefix string, limit int) (Graph, []NodeView, error) {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return Graph{}, nil, invalidf("query is required")
	}
	limit = clamp(limit, DefaultLimit, MaxLimit)
	ctx, sp := span(ctx, "graph.find")
	defer sp.End()
	start, tier := time.Now(), ""
	var out []NodeView
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		mctx, msp := span(ctx, "graph.find.match")
		rows, err := q.FindCodeNodes(mctx, db.FindCodeNodesParams{GraphID: g.ID, Exact: query, Prefix: likePrefix(query),
			Pattern: "%" + likeEscape(query) + "%", Kinds: nonNil(kinds), FileLike: fileLike(pathPrefix), MaxRows: maxRows(limit)})
		msp.SetAttributes(attribute.Int("db.response.returned_rows", len(rows)))
		msp.End()
		if err != nil || len(rows) > 0 {
			for i, r := range rows {
				if i == 0 {
					tier = matchTier(r.MatchRank) // rows come best rank first
				}
				out = append(out, nodeView(r.CodeNode, true))
			}
			return err
		}
		if !fuzzyQueryOK(query) {
			return nil
		}
		fctx, fsp := span(ctx, "graph.find.fuzzy")
		out, err = fuzzyFind(fctx, q, g.ID, query, kinds, pathPrefix, limit)
		fsp.SetAttributes(attribute.Int("db.response.returned_rows", len(out)))
		fsp.End()
		if len(out) > 0 {
			tier = "fuzzy"
		}
		return err
	})
	s.observe(ctx, "find", tier, start, err)
	return g, out, err
}

// fileLike is the LIKE pattern for files under a path prefix, or "" for
// any file. "./internal/" and "/internal/" mean "internal/".
func fileLike(prefix string) string {
	if prefix = lookup.CleanPathPrefix(prefix); prefix == "" {
		return ""
	}
	return likePrefix(prefix)
}

// NodeDetail is a node with its direct neighbours.
type NodeDetail struct {
	Node NodeView   `json:"node"`
	Out  []Neighbor `json:"outgoing"`
	In   []Neighbor `json:"incoming"`
	// Groups are the flows and change sets the node is a member of
	// (groups.go).
	Groups []Group `json:"groups"`
	// ExternalUses are the node's uses of dependency symbols, each with
	// the dependency graph's node it resolved to; UsedBy, on a dependency
	// graph's node, is the caller's code that uses it.
	ExternalUses []ExternalUse  `json:"external_uses,omitempty"`
	UsedBy       []ExternalUser `json:"used_by,omitempty"`
	// FileCommits is how many of the history's counted commits changed the
	// node's file, rounded down to a power of two (its churn node; 0 without
	// one). Hotspot marks a function graph_report would rank as a hotspot:
	// complex, outside test and generated code, in a file that changes
	// (docs/decisions/code-complexity.md).
	FileCommits int  `json:"file_commits,omitempty"`
	Hotspot     bool `json:"hotspot,omitempty"`
	// Rules, on a package or file node of a graph with a rules file, are
	// the architecture rules that name its module, each with the
	// violations that involve the module (code-graph-rules.md).
	Rules []NodeRule `json:"rules,omitempty"`
}

// Node returns one node (by key or unique name) and up to limit neighbours
// in each direction.
func (s *Service) Node(ctx context.Context, p access.Caller, ref GraphRef, sel string, limit int) (Graph, NodeDetail, error) {
	var d NodeDetail
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		n, err := resolveNode(ctx, q, g.ID, sel)
		if err != nil {
			return err
		}
		d.Node = nodeView(n, false)
		if d.FileCommits, err = fileChurn(ctx, q, g.ID, n.FilePath); err != nil {
			return err
		}
		d.Hotspot = d.FileCommits > 0 && d.Node.Complexity >= hotspotMinComplexity && !plumbing(n.Attrs)
		if d.Out, d.In, err = neighbors(ctx, q, n.ID, "any", nil, clamp(limit, DefaultLimit, MaxLimit)); err != nil {
			return err
		}
		if d.Groups, err = groupsOf(ctx, q, g.ID, []uuid.UUID{n.ID}, nil, nil); err != nil {
			return err
		}
		if n.Kind == "package" || n.Kind == "file" {
			if d.Rules, err = nodeRules(ctx, q, g, n.Key); err != nil {
				return err
			}
		}
		lim := clamp(limit, DefaultLimit, MaxLimit)
		if g.reference {
			d.UsedBy, err = externalUsers(ctx, q, n.ID, lim)
			return err
		}
		d.ExternalUses, err = externalUses(ctx, q, n.ID, lim)
		return err
	})
	return g, d, err
}

// Neighbors lists a node's direct neighbours. direction is out, in or any.
func (s *Service) Neighbors(ctx context.Context, p access.Caller, ref GraphRef, sel, direction string, kinds []string, limit int) (Graph, NodeView, []Neighbor, error) {
	direction, err := parseDirection(direction)
	if err != nil {
		return Graph{}, NodeView{}, nil, err
	}
	var root NodeView
	var out []Neighbor
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		n, err := resolveNode(ctx, q, g.ID, sel)
		if err != nil {
			return err
		}
		root = nodeView(n, true)
		o, i, err := neighbors(ctx, q, n.ID, direction, kinds, clamp(limit, DefaultLimit, MaxLimit))
		out = append(o, i...)
		return err
	})
	return g, root, out, err
}

func neighbors(ctx context.Context, q *db.Queries, id uuid.UUID, direction string, kinds []string, limit int) (out, in []Neighbor, err error) {
	if direction == "out" || direction == "any" {
		rows, err := q.CodeOutgoing(ctx, db.CodeOutgoingParams{NodeID: id, Kinds: nonNil(kinds), MaxRows: maxRows(limit)})
		if err != nil {
			return nil, nil, err
		}
		for _, r := range rows {
			out = append(out, Neighbor{Direction: "out", Kind: r.EdgeKind, Provenance: r.Provenance,
				Confidence: int(r.Confidence), Line: intOf(r.Line), Node: nodeView(r.CodeNode, true)})
		}
	}
	if direction == "in" || direction == "any" {
		rows, err := q.CodeIncoming(ctx, db.CodeIncomingParams{NodeID: id, Kinds: nonNil(kinds), MaxRows: maxRows(limit)})
		if err != nil {
			return nil, nil, err
		}
		for _, r := range rows {
			in = append(in, Neighbor{Direction: "in", Kind: r.EdgeKind, Provenance: r.Provenance,
				Confidence: int(r.Confidence), Line: intOf(r.Line), Node: nodeView(r.CodeNode, true)})
		}
	}
	return out, in, nil
}

// Subgraph is the result of a traversal.
type Subgraph struct {
	Root  NodeView   `json:"root"`
	Nodes []NodeView `json:"nodes"`
	Edges []EdgeView `json:"edges"`
	// Capped means the traversal or the output hit a limit.
	Capped bool `json:"capped,omitempty"`
	// Stale means the graph has changed since pgGraph last rebuilt its
	// projection, which reads use (migration 00053): code changed in the
	// last few minutes may be missing until the graph worker maintains it.
	Stale bool `json:"stale,omitempty"`
}

// Traverse walks the graph from a node with pgGraph, up to depth hops in
// direction (out, in or any) along the given edge kinds (all if empty), and
// returns at most limit nodes nearest first, with the edges among them.
func (s *Service) Traverse(ctx context.Context, p access.Caller, ref GraphRef, sel string, depth int, direction string, kinds []string, limit int) (Graph, Subgraph, error) {
	direction, err := parseDirection(direction)
	if err != nil {
		return Graph{}, Subgraph{}, err
	}
	var sg Subgraph
	g, err := s.read(ctx, p, ref, func(q *db.Queries, tx pgx.Tx, g Graph) error {
		n, err := resolveNode(ctx, q, g.ID, sel)
		if err != nil {
			return err
		}
		sg.Root = nodeView(n, true)
		sg, err = subgraph(ctx, q, tx, g.ID, n, clamp(depth, DefaultDepth, MaxDepth), direction, kinds, clamp(limit, 50, MaxLimit),
			readsPlanning(p, ref))
		return err
	})
	return g, sg, err
}

// traverseSQL runs pgGraph's traverse through cb_graph_traverse
// (migration 00051, docs/decisions/graph-reader-functions.md), which checks
// the caller's access to the graph and keeps the search inside it, without
// pgGraph's per-query RLS enforcement. Every argument has its exact type.
const traverseSQL = `
SELECT node_id, depth, capped
FROM cb_graph_traverse($1::uuid, $2::uuid, $3::integer, $4::text[], $5::text, $6::integer)`

// planning says the caller reads the graph's planning file. Without it,
// the traversal follows only the other kinds of edge: the kinds asked for
// less the planning file's, or, when none are asked for, every kind the
// caller sees, which row security keeps to the code's. cb_graph_traverse
// reads past row security, so its hidden nodes would otherwise count
// toward the limit and cap the code's.
func subgraph(ctx context.Context, q *db.Queries, tx pgx.Tx, graph uuid.UUID, root db.CodeNode, depth int, direction string, kinds []string, limit int,
	planning bool) (Subgraph, error) {
	sg := Subgraph{Root: nodeView(root, true)}
	if !planning {
		if len(kinds) == 0 {
			var err error
			if kinds, err = q.VisibleCodeEdgeKinds(ctx, graph); err != nil {
				return sg, err
			}
		}
		kinds = slices.DeleteFunc(slices.Clone(kinds), isPlanningEdgeKind)
		if len(kinds) == 0 {
			kinds = []string{"-"} // nothing to follow
		}
	}
	edgeTypes, none, err := presentKinds(ctx, q, graph, kinds)
	if err == nil && !none && root.FilePath == PlanningPath {
		edgeTypes, none, err = unprojected(ctx, q, graph, kinds, edgeTypes)
	}
	if err != nil || none {
		d := 0
		sg.Root.Depth = &d
		sg.Nodes = []NodeView{sg.Root}
		return sg, err
	}
	// pgGraph's traverse treats direction "any" as "out" (seen with 1.2.1:
	// from a function with callers and callees, "any" returned only its
	// callees). So "any" is the union of an outgoing and an incoming
	// traversal, each node at its nearest depth. That never turns
	// mid-path, which a true undirected walk would: through contains,
	// that walk reaches a file's every declaration in two hops.
	dirs := []string{direction}
	if direction == "any" {
		dirs = []string{"out", "in"}
	}
	depths := map[uuid.UUID]int{}
	var order []uuid.UUID
	for _, dir := range dirs {
		capped, err := traverseInto(ctx, tx, graph, root.ID, depth, edgeTypes, dir, limit+1, depths, &order)
		if err != nil {
			return sg, err
		}
		sg.Capped = sg.Capped || capped
	}
	if sg.Stale, err = graphStale(ctx, tx, graph); err != nil {
		return sg, err
	}
	// The nodes the caller sees (the policies hide the rest), before the
	// limit: a hidden node takes no place, and says nothing by its absence.
	nodes, err := q.CodeNodesByID(ctx, order)
	if err != nil {
		return sg, err
	}
	seen := make(map[uuid.UUID]bool, len(nodes))
	for _, n := range nodes {
		seen[n.ID] = true
	}
	order = slices.DeleteFunc(order, func(id uuid.UUID) bool { return !seen[id] })
	// Nearest first, so a limit keeps the closest nodes of either side.
	slices.SortStableFunc(order, func(a, b uuid.UUID) int { return depths[a] - depths[b] })
	if len(order) > limit {
		order, sg.Capped = order[:limit], true
		kept := make(map[uuid.UUID]bool, len(order))
		for _, id := range order {
			kept[id] = true
		}
		nodes = slices.DeleteFunc(nodes, func(n db.CodeNode) bool { return !kept[n.ID] })
	}
	keys := map[uuid.UUID]string{}
	for _, n := range nodes {
		keys[n.ID] = n.Key
		v := nodeView(n, true)
		d := depths[n.ID]
		v.Depth = &d
		sg.Nodes = append(sg.Nodes, v)
	}
	slices.SortFunc(sg.Nodes, func(a, b NodeView) int {
		if *a.Depth != *b.Depth {
			return *a.Depth - *b.Depth
		}
		return strings.Compare(a.Key, b.Key)
	})
	edges, err := q.CodeEdgesAmong(ctx, db.CodeEdgesAmongParams{GraphID: graph, Ids: order, MaxRows: int32(4 * MaxLimit)})
	if err != nil {
		return sg, err
	}
	for _, e := range edges {
		if len(kinds) > 0 && !slices.Contains(kinds, e.Kind) {
			continue
		}
		sg.Edges = append(sg.Edges, EdgeView{Src: keys[e.Src], Dst: keys[e.Dst], Kind: e.Kind, Provenance: e.Provenance,
			Confidence: int(e.Confidence), File: e.OriginPath, Line: intOf(e.Line)})
	}
	slices.SortFunc(sg.Edges, func(a, b EdgeView) int {
		return strings.Compare(a.Src+"\x00"+a.Dst+"\x00"+a.Kind, b.Src+"\x00"+b.Dst+"\x00"+b.Kind)
	})
	return sg, nil
}

// traverseInto runs one pgGraph traversal from root and records each node
// reached at its smallest depth, appending nodes not seen before to order.
func traverseInto(ctx context.Context, tx pgx.Tx, graph, root uuid.UUID, depth int, edgeTypes []string, direction string, limit int,
	depths map[uuid.UUID]int, order *[]uuid.UUID) (capped bool, err error) {
	rows, err := tx.Query(ctx, traverseSQL, graph, root, depth, edgeTypes, direction, limit)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var d int
		var c bool
		if err := rows.Scan(&id, &d, &c); err != nil {
			return false, err
		}
		capped = capped || c
		if prev, seen := depths[id]; !seen {
			depths[id] = d
			*order = append(*order, id)
		} else if d < prev {
			depths[id] = d
		}
	}
	return capped, rows.Err()
}

// PathStep is one node on a path, with the edge that led to it.
type PathStep struct {
	Node NodeView `json:"node"`
	Via  string   `json:"via,omitempty"` // edge kind from the previous step
	// Reverse marks an edge that runs from this step to the previous one
	// (on converging and diverging paths).
	Reverse bool `json:"reverse,omitempty"`
}

// Path is a shortest path between two nodes.
type Path struct {
	Found bool `json:"found"`
	// Direction is "forward" when the edges run from the first node to the
	// second, "reverse" when they run from the second to the first,
	// "converging" when both reach Meet, and "diverging" when Meet reaches
	// both (mixedpath.go).
	Direction string     `json:"direction,omitempty"`
	Meet      string     `json:"meet,omitempty"`
	Steps     []PathStep `json:"steps,omitempty"`
	// Stale means the graph has changed since pgGraph last rebuilt its
	// projection, which paths are searched in (migration 00053): code
	// changed in the last few minutes may be missing until the graph worker
	// maintains it.
	Stale bool `json:"stale,omitempty"`
	// Limited means a directed search hit the graph engine's per-query
	// memory limit (graph.query_memory_mb) and was given up: a path that
	// way may exist. The other direction and the path that turns once are
	// still looked for.
	Limited bool `json:"limited,omitempty"`
}

// The shortest path runs through cb_graph_shortest_path (migration 00051),
// which checks access, keeps the search in the graph and returns no path
// that leaves it. pgGraph's edge-type overload treats a NULL list as "no
// edge types", so the function takes NULL for every kind and uses the
// overload without one.
const (
	shortestPathSQL = `
SELECT node_id, edge_label
FROM cb_graph_shortest_path($1::uuid, $2::uuid, $3::uuid, $4::integer, NULL::text[])`
	shortestPathKindsSQL = `
SELECT node_id, edge_label
FROM cb_graph_shortest_path($1::uuid, $2::uuid, $3::uuid, $4::integer, $5::text[])`
)

// ShortestPath finds the shortest directed path from one node to another
// along the given edge kinds (all if empty), trying the reverse direction
// when there is none, and then, unless directed, a path that turns once
// (mixedpath.go).
func (s *Service) ShortestPath(ctx context.Context, p access.Caller, ref GraphRef, from, to string, maxDepth int, kinds []string, directed bool) (Graph, Path, error) {
	var path Path
	g, err := s.read(ctx, p, ref, func(q *db.Queries, tx pgx.Tx, g Graph) error {
		a, err := resolveNode(ctx, q, g.ID, from)
		if err != nil {
			return err
		}
		b, err := resolveNode(ctx, q, g.ID, to)
		if err != nil {
			return err
		}
		edgeTypes, none, err := presentKinds(ctx, q, g.ID, kinds)
		if err != nil || none {
			return err
		}
		depth := clamp(maxDepth, MaxPathDepth, MaxPathDepth)
		stale, err := graphStale(ctx, tx, g.ID)
		if err != nil {
			return err
		}
		defer func() { path.Stale = stale }()
		limited := false
		defer func() { path.Limited = limited }()
		// cb_graph_shortest_path reads past row security, so its shortest
		// path may cross a node the caller doesn't see: a planning node, or
		// a private project. Then the search runs again without the
		// planning file's edges, which is where every hidden node is. As
		// those edges are written today (from an issue, to code, an issue,
		// a project or an iteration), no hidden node is ever inside a
		// directed path, so this guards what may come.
		var codeKinds []string
		retried := false
		withoutPlanning := func() (bool, error) {
			if retried {
				return false, nil
			}
			retried = true
			ks := kinds
			if len(ks) == 0 {
				var err error
				if ks, err = q.VisibleCodeEdgeKinds(ctx, g.ID); err != nil {
					return false, err
				}
			}
			ks = slices.DeleteFunc(slices.Clone(ks), isPlanningEdgeKind)
			if len(ks) == 0 {
				return false, nil
			}
			codeKinds = ks
			return true, nil
		}
		dirs := []struct {
			name     string
			src, dst db.CodeNode
		}{{"forward", a, b}, {"reverse", b, a}}
		for i := 0; i < len(dirs); i++ {
			dir := dirs[i]
			args := []any{g.ID, dir.src.ID, dir.dst.ID, depth}
			query := shortestPathSQL
			switch {
			case codeKinds != nil:
				query, args = shortestPathKindsSQL, append(args, codeKinds)
			case len(edgeTypes) > 0:
				query, args = shortestPathKindsSQL, append(args, edgeTypes)
			}
			ids, via, err := directedPath(ctx, tx, query, args)
			if errors.Is(err, errQueryLimit) {
				limited = true
				continue
			}
			if err != nil {
				return err
			}
			if len(ids) == 0 {
				continue
			}
			nodes, err := q.CodeNodesByID(ctx, ids)
			if err != nil {
				return err
			}
			byID := map[uuid.UUID]db.CodeNode{}
			for _, n := range nodes {
				byID[n.ID] = n
			}
			// A node hidden from the caller cannot be on a path it sees.
			if slices.ContainsFunc(ids, func(id uuid.UUID) bool { _, ok := byID[id]; return !ok }) {
				again, err := withoutPlanning()
				if err != nil {
					return err
				}
				if again {
					i = -1 // both directions again, along the code's edges
				}
				continue
			}
			path = Path{Found: true, Direction: dir.name}
			for i, id := range ids {
				st := PathStep{Node: nodeView(byID[id], true)}
				if i > 0 {
					st.Via = via[i]
				}
				path.Steps = append(path.Steps, st)
			}
			return nil
		}
		if directed || a.ID == b.ID {
			return nil
		}
		mp, dir, err := mixedPath(ctx, q, g.ID, a.ID, b.ID, depth, kinds)
		if err != nil || mp == nil {
			return err
		}
		nodes, err := q.CodeNodesByID(ctx, mp.ids)
		if err != nil {
			return err
		}
		byID := map[uuid.UUID]db.CodeNode{}
		for _, n := range nodes {
			byID[n.ID] = n
		}
		// A node hidden from the caller cannot be on a path it sees.
		for _, id := range mp.ids {
			if _, ok := byID[id]; !ok {
				return nil
			}
		}
		path = Path{Found: true, Direction: dir, Meet: byID[mp.meet].Key}
		for i, id := range mp.ids {
			path.Steps = append(path.Steps, PathStep{Node: nodeView(byID[id], true), Via: mp.via[i], Reverse: mp.reverse[i]})
		}
		return nil
	})
	return g, path, err
}

// graphStale reports whether graph has changed since the projection that
// reads use was built (cb_graph_stale, migration 00053).
func graphStale(ctx context.Context, tx pgx.Tx, graph uuid.UUID) (bool, error) {
	var stale bool
	err := tx.QueryRow(ctx, `SELECT cb_graph_stale($1::uuid)`, graph).Scan(&stale)
	return stale, err
}

// errQueryLimit is a graph query given up at the engine's resource limit.
var errQueryLimit = errors.New("graph query resource limit")

// directedPath runs one pgGraph shortest-path query in a savepoint. A
// search that exceeds the engine's per-query limits (SQLSTATE 54000,
// program_limit_exceeded: a wide fan-out under RLS fills its visibility
// cache) is rolled back and reported as errQueryLimit, so the transaction
// stays usable for the other searches.
func directedPath(ctx context.Context, tx pgx.Tx, query string, args []any) (ids []uuid.UUID, via []string, err error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if err != nil {
			_ = sp.Rollback(ctx)
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "54000" {
				ids, via, err = nil, nil, errQueryLimit
			}
			return
		}
		err = sp.Commit(ctx)
	}()
	rows, err := sp.Query(ctx, query, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var label string
		if err := rows.Scan(&id, &label); err != nil {
			return nil, nil, err
		}
		ids, via = append(ids, id), append(via, label)
	}
	return ids, via, rows.Err()
}

// Impact lists what depends on a node, transitively.
type Impact struct {
	Node NodeView `json:"node"`
	// Stale means the graph has changed since pgGraph last rebuilt its
	// projection, which dependents come from (migration 00053): code
	// changed in the last few minutes may be missing until the graph
	// worker maintains it.
	Stale      bool         `json:"stale,omitempty"`
	Dependents []NodeView   `json:"dependents"`
	Files      []FileImpact `json:"files"`
	// Tests are the affected test cases (at most 200, nearest first),
	// looked for beyond depth (testDepth), and TestRuns the commands that
	// run them. TestsCapped means the search for them stopped early.
	Tests    []TestCase `json:"tests"`
	TestRuns []TestRun  `json:"test_runs"`
	// ChangesWith are the files that usually change with the node's file
	// (co-change.md): a change to it may need them too.
	ChangesWith []ChangePartner `json:"changes_with"`
	// Documents are the documents describing the node's file, or, for a
	// document, the files it describes (doc-history-links.md).
	Documents []DocLink `json:"documents"`
	// Groups are the flows the node is in and the change sets of its file
	// (groups.go).
	Groups []Group `json:"groups"`
	// MetricSources, for a metric, alert, recording rule or panel, are the
	// code defining the metrics it watches; Tests include theirs, nearest
	// first, so tests asserting on the metric lead (monitors.go).
	MetricSources []NodeView `json:"metric_sources,omitempty"`
	// Monitors are the alerts, recording rules and panels on metrics the
	// node records (monitors.go).
	Monitors []Monitor `json:"monitors"`
	// Hotspots are the hotspots among the node and its dependents,
	// riskiest first (at most 20; docs/decisions/code-complexity.md):
	// complex code that changes often, which the change reaches.
	Hotspots    []Hotspot `json:"hotspots"`
	Capped      bool      `json:"capped,omitempty"`
	TestsCapped bool      `json:"tests_capped,omitempty"`
}

// FileImpact counts affected nodes per file.
type FileImpact struct {
	Path  string `json:"path"`
	Nodes int    `json:"nodes"`
}

// Affected follows dependency edges backwards from a node: who calls,
// imports, inherits from or references it, up to depth hops.
func (s *Service) Affected(ctx context.Context, p access.Caller, ref GraphRef, sel string, depth, limit int) (Graph, Impact, error) {
	var im Impact
	g, err := s.read(ctx, p, ref, func(q *db.Queries, tx pgx.Tx, g Graph) error {
		n, err := resolveNode(ctx, q, g.ID, sel)
		if err != nil {
			return err
		}
		def := 3
		if n.Kind == DependencyNodeKind {
			def = MaxDepth // through lockfile chains to the manifests and code
		}
		sg, err := subgraph(ctx, q, tx, g.ID, n, clamp(depth, def, MaxDepth), "in", DependencyKinds, clamp(limit, 100, MaxLimit), false)
		if err != nil {
			return err
		}
		im.Node, im.Capped, im.Stale = sg.Root, sg.Capped, sg.Stale
		files := map[string]int{}
		keys := []string{n.Key}
		for _, v := range sg.Nodes {
			if v.Key == n.Key {
				continue
			}
			im.Dependents = append(im.Dependents, v)
			keys = append(keys, v.Key)
			files[v.File]++
		}
		if im.Hotspots, err = hotspotsAmong(ctx, q, g.ID, keys); err != nil {
			return err
		}
		for f, c := range files {
			im.Files = append(im.Files, FileImpact{Path: f, Nodes: c})
		}
		srcIDs, sources, err := metricSources(ctx, q, g.ID, n)
		if err != nil {
			return err
		}
		im.MetricSources = sources
		deep, capped, err := reachTests(ctx, q, g.ID, append([]uuid.UUID{n.ID}, srcIDs...))
		if err != nil {
			return err
		}
		im.TestsCapped = capped
		im.Tests, im.TestRuns = affectedTests(withTests(im.Dependents, deep))
		if im.Monitors, err = monitorsOf(ctx, q, g.ID, []uuid.UUID{n.ID}); err != nil {
			return err
		}
		if im.ChangesWith, err = changePartners(ctx, q, g.ID, []string{n.FilePath}, nil); err != nil {
			return err
		}
		if im.Documents, err = docLinks(ctx, q, g.ID, []string{n.FilePath}, nil, true); err != nil {
			return err
		}
		if im.Groups, err = groupsOf(ctx, q, g.ID, []uuid.UUID{n.ID}, []string{n.FilePath}, nil); err != nil {
			return err
		}
		slices.SortFunc(im.Files, func(a, b FileImpact) int {
			if a.Nodes != b.Nodes {
				return b.Nodes - a.Nodes
			}
			return strings.Compare(a.Path, b.Path)
		})
		return nil
	})
	im.Monitors = nonNilSlice(im.Monitors)
	return g, im, err
}

// Hubs lists the most-connected nodes (graphify's "god nodes"). File and
// manifest nodes are excluded unless includeFiles, dependencies always,
// test and generated code unless
// includePlumbing: generated stubs and a sqlc Queries struct otherwise fill
// the top ranks.
func (s *Service) Hubs(ctx context.Context, p access.Caller, ref GraphRef, limit int, includeFiles, includePlumbing, byDegree bool) (Graph, []NodeView, error) {
	exclude := []string{"file", ChangePairKind, DocLinkKind, FlowKind, ChangeSetKind, ChurnKind, DependencyNodeKind}
	if includeFiles {
		exclude = []string{ChangePairKind, DocLinkKind, FlowKind, ChangeSetKind, ChurnKind, DependencyNodeKind}
	}
	limit = clamp(limit, DefaultLimit, MaxLimit)
	rows := limit
	if !includePlumbing || !includeFiles {
		rows = limit * 10
	}
	var out []NodeView
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		ns, err := q.CodeHubs(ctx, db.CodeHubsParams{GraphID: g.ID, ExcludeKinds: exclude, ByDegree: byDegree, MaxRows: maxRows(rows)})
		for _, n := range ns {
			if len(out) < limit && (includePlumbing || !plumbing(n.Attrs)) && (includeFiles || !manifestNode(n.Attrs)) {
				out = append(out, nodeView(n, true))
			}
		}
		return err
	})
	return g, out, err
}

// Stats summarises a graph.
type Stats struct {
	Files int64            `json:"files"`
	Nodes map[string]int64 `json:"nodes_by_kind"`
	Edges []EdgeCount      `json:"edges_by_kind"`
}

// EdgeCount counts edges of one kind and provenance.
type EdgeCount struct {
	Kind       string `json:"kind"`
	Provenance string `json:"provenance"`
	Edges      int64  `json:"edges"`
}

// GraphStats counts a graph's files, nodes and edges.
func (s *Service) GraphStats(ctx context.Context, p access.Caller, ref GraphRef) (Graph, Stats, error) {
	var st Stats
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		var err error
		st, err = graphStats(ctx, q, g)
		return err
	})
	return g, st, err
}

func graphStats(ctx context.Context, q *db.Queries, g Graph) (Stats, error) {
	st := Stats{Nodes: map[string]int64{}}
	var err error
	if st.Files, err = q.CodeFileCount(ctx, g.ID); err != nil {
		return st, err
	}
	nodes, err := q.CodeNodeKindCounts(ctx, g.ID)
	if err != nil {
		return st, err
	}
	for _, n := range nodes {
		st.Nodes[n.Kind] = n.Nodes
	}
	edges, err := q.CodeEdgeKindCounts(ctx, g.ID)
	for _, e := range edges {
		st.Edges = append(st.Edges, EdgeCount{Kind: e.Kind, Provenance: e.Provenance, Edges: e.Edges})
	}
	return st, err
}

// presentKinds narrows requested edge kinds to those present in the graph:
// pgGraph rejects a kind it has never seen. An empty request means all
// kinds (nil); none reports that no requested kind occurs at all.
func presentKinds(ctx context.Context, q *db.Queries, graph uuid.UUID, kinds []string) (present []string, none bool, err error) {
	if len(kinds) == 0 {
		return nil, false, nil
	}
	present, err = q.PresentCodeEdgeKinds(ctx, db.PresentCodeEdgeKindsParams{GraphID: graph, Kinds: kinds})
	return present, err == nil && len(present) == 0, err
}

func nodeView(n db.CodeNode, short bool) NodeView {
	v := NodeView{Key: n.Key, Kind: n.Kind, Name: n.Name, QualifiedName: deref(n.QualifiedName), File: n.FilePath,
		Language: deref(n.Language), StartLine: intOf(n.StartLine), EndLine: intOf(n.EndLine),
		Signature: deref(n.Signature), Summary: deref(n.Summary), Degree: int(n.Degree), HubScore: n.HubScore, Test: testInfo(n.Attrs)}
	a := measuredAttrs(n.Attrs)
	v.UnlinkedCalls, v.UnresolvedCalls, v.Complexity, v.Nesting = a.Unlinked, a.Unresolved, a.Complexity, a.Nesting
	v.UnresolvedImports = a.UnresolvedImports
	if n.Community != nil {
		c := int(*n.Community)
		v.Community = &c
	}
	if short {
		v.Summary = truncate(v.Summary, maxSummaryInList)
	}
	return v
}

// nodeMeasures are the attributes a node's listing reports as counts.
type nodeMeasures struct {
	Unlinked   int `json:"unlinked_calls"`   // AttrUnlinkedCalls
	Unresolved int `json:"unresolved_calls"` // AttrUnresolvedCalls
	Complexity int `json:"complexity"`       // AttrComplexity
	Nesting    int `json:"nesting"`          // AttrNesting
	// AttrUnresolvedImports
	UnresolvedImports int `json:"unresolved_imports"`
}

// measuredAttrs reads a node's nodeMeasures, parsing its attributes only
// when one may be there.
func measuredAttrs(attrs []byte) nodeMeasures {
	var a nodeMeasures
	if !bytes.Contains(attrs, []byte(`_calls"`)) && !bytes.Contains(attrs, []byte(`"complexity"`)) &&
		!bytes.Contains(attrs, []byte(`_imports"`)) {
		return a
	}
	if json.Unmarshal(attrs, &a) != nil {
		return nodeMeasures{}
	}
	return a
}

// CallersNote explains, for a declaration whose incoming calls may be
// incomplete, why: "" when nothing says so.
func CallersNote(n NodeView) string {
	if n.UnlinkedCalls == 0 {
		return ""
	}
	return fmt.Sprintf("%d calls name %s but were not linked to it: too many declarations share the name %q to tell which "+
		"one each call runs, so its callers here may be incomplete; search for the name to find them", n.UnlinkedCalls, n.Key, n.Name)
}

func parseDirection(d string) (string, error) {
	switch d {
	case "", "any", "both":
		return "any", nil
	case "out", "outgoing":
		return "out", nil
	case "in", "incoming":
		return "in", nil
	}
	return "", invalidf("direction must be out, in or any")
}

// maxRows is n as a query's row limit: never negative, and at most the
// int32 the query takes.
func maxRows(n int) int32 {
	switch {
	case n < 0:
		return 0
	case n > math.MaxInt32:
		return math.MaxInt32
	}
	return int32(n)
}

// int32Of is v clamped to the int32 range, for a line number: validate
// refuses negative ones, and no real file reaches the top of the range.
func int32Of(v int) int32 {
	switch {
	case v > math.MaxInt32:
		return math.MaxInt32
	case v < math.MinInt32:
		return math.MinInt32
	}
	return int32(v)
}

func clamp(v, def, max int) int {
	if v <= 0 {
		return def
	}
	return min(v, max)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func intOf(p *int32) int {
	if p == nil {
		return 0
	}
	return int(*p)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func likePrefix(s string) string { return likeEscape(s) + "%" }

// fileChurn is the commits of file p's churn node, 0 without one.
func fileChurn(ctx context.Context, q *db.Queries, graph uuid.UUID, p string) (int, error) {
	if p == "" {
		return 0, nil
	}
	c, err := q.CodeFileChurn(ctx, db.CodeFileChurnParams{GraphID: graph, Path: p})
	return int(c), err
}

// Owner is the repo the graph belongs to, as resolved for the caller.
func (g Graph) Owner() access.Repo { return g.repo }
