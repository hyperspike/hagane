package codegraph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Issues and projects in the code graph (docs/design/planning.md §6).
// WritePlanning, and nothing else, writes them into the synthetic file
// PlanningPath of the default branch's graph:
//
//   - an IssueKind node per issue that isn't confidential, keyed IssueKey,
//     with its title, state, type, labels, issue fields, and the projects,
//     iterations and status it has (attrs, PlanningIssue);
//   - a ProjectKind node per project, keyed ProjectKey, and an
//     IterationKind node per iteration its issues are in, keyed
//     IterationKey, each with attrs.project_id;
//   - ChildOfKind, BlocksKind and RelatesToKind edges between issues;
//     ResolvedByKind edges from an issue to the files and symbols its
//     merged pull requests changed; InProjectKind and InIterationKind
//     edges from an issue to its projects and iterations.
//
// A private project's nodes are read only by those Hagane says may read
// the project (access.Grants.ReadProjects): the graph database's policies
// hide its project and iteration nodes and the edges to them (codeboard
// 00069), and planningIssue drops it from an issue's attributes. No other
// read shows a node's attributes.
//
// The planning file is not code: it is left out of degrees, communities,
// hub scores, layouts, reports, embeddings, the change log and the
// comparison of branches. pgGraph's traversals never follow InProjectKind
// or InIterationKind (unprojected), because they run outside the
// policies; the neighbours read shows those edges.
const (
	PlanningPath = ".hagane/planning"

	IssueKind     = "issue"
	ProjectKind   = "project"
	IterationKind = "iteration"

	ChildOfKind      = "child_of"
	BlocksKind       = "blocks"
	RelatesToKind    = "relates_to"
	ResolvedByKind   = "resolved_by"
	InProjectKind    = "in_project"
	InIterationKind  = "in_iteration"
	maxIssueDepth    = 8
	maxPlanningPaths = 300
)

// IssueKey is issue n's key.
func IssueKey(n int64) string { return fmt.Sprintf("issue:%d", n) }

// ProjectKey is the key of owner's project n.
func ProjectKey(owner string, n int64) string { return fmt.Sprintf("project:%s/%d", owner, n) }

// IterationKey is the key of iteration id of owner's project n.
func IterationKey(owner string, n int64, id string) string {
	return fmt.Sprintf("iteration:%s/%d/%s", owner, n, id)
}

var planningPrefixes = []string{"issue:", "project:", "iteration:"}

func planningKey(key string) bool {
	return slices.ContainsFunc(planningPrefixes, func(p string) bool { return strings.HasPrefix(key, p) })
}

// PlanningApart keeps extracted files from the planning file's ground: a
// file at PlanningPath, or one defining a node keyed as planning nodes
// are (a file named issue:5 at the root), is dropped, and an edge from
// another file to such a key goes. So nothing but the planning file
// touches its nodes, which the read policies rely on.
func PlanningApart(files []File) []File {
	out := files[:0:0]
	for _, f := range files {
		if f.Path == PlanningPath || slices.ContainsFunc(f.Nodes, func(n Node) bool { return planningKey(n.Key) }) {
			continue
		}
		if slices.ContainsFunc(f.Edges, func(e Edge) bool { return planningKey(e.Dst) }) {
			f.Edges = slices.DeleteFunc(slices.Clone(f.Edges), func(e Edge) bool { return planningKey(e.Dst) })
		}
		out = append(out, f)
	}
	return out
}

// planningEdgeKinds are the planning file's edge kinds; no extractor uses
// them.
var planningEdgeKinds = []string{ChildOfKind, BlocksKind, RelatesToKind, ResolvedByKind, InProjectKind, InIterationKind}

func isPlanningEdgeKind(k string) bool { return slices.Contains(planningEdgeKinds, k) }

// readsPlanning says p reads the planning file of ref's graph.
func readsPlanning(p access.Caller, ref GraphRef) bool {
	return ref.Dependency == "" && slices.Contains(p.Grants.PlanningRepos, ref.RepoID)
}

// unprojected is the edge kinds a pgGraph traversal from a planning node
// may follow: kinds, or when kinds is empty the links between issues,
// resolved_by and the code's dependency and structural kinds, each
// without InProjectKind and InIterationKind. A traversal runs outside the
// policies, so it must not reach a project the caller can't read.
func unprojected(ctx context.Context, q *db.Queries, graph uuid.UUID, kinds, present []string) (out []string, none bool, err error) {
	if len(kinds) == 0 {
		all := append([]string{ChildOfKind, BlocksKind, RelatesToKind, ResolvedByKind}, DependencyKinds...)
		all = append(all, structuralKinds...)
		slices.Sort(all)
		if present, none, err = presentKinds(ctx, q, graph, slices.Compact(all)); err != nil || none {
			return nil, true, err
		}
	}
	out = slices.DeleteFunc(slices.Clone(present), func(k string) bool { return k == InProjectKind || k == InIterationKind })
	return out, len(out) == 0, nil
}

// PlanningWrite is what WritePlanning did.
type PlanningWrite struct {
	// Written: the default branch has a graph, and its planning file is f.
	Written bool
	// Changed counts the nodes and edges written or removed, in every
	// graph of the repo. Zero means nothing changed.
	Changed int64
}

// WritePlanning brings the planning files of repo's graphs to f: the
// default branch's graph (defaultRef) gets f, and every other branch's
// graph loses any it has. A nil f removes them all, which is what a
// rewrite that can't read the planning does, so nothing stale stays.
//
// It writes only what changed: the nodes whose content differs, the edges
// that went or came. It is not an ingest: the graph's head, state version
// and change log stay as they are, and nothing is embedded, so the
// planning shows nowhere a graph's history is read. A full ingest leaves
// the planning file be (ingest.go), so a build never undoes a rewrite.
func (s *Service) WritePlanning(ctx context.Context, p access.Caller, repo, org uuid.UUID, name, defaultRef string, f *File) (PlanningWrite, error) {
	var out PlanningWrite
	if f != nil && f.Path != PlanningPath {
		return out, invalidf("the planning file is %s", PlanningPath)
	}
	if err := requireWrite(p, repo); err != nil {
		return out, err
	}
	// Every graph of the repo, with a head or not: one without loses its
	// planning (writePlanning).
	type graph struct {
		ID  uuid.UUID
		Ref string
	}
	var gs []graph
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, ref FROM code_graphs WHERE repo_id = $1 ORDER BY ref`, repo)
		if err != nil {
			return err
		}
		gs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[graph])
		return err
	})
	if err != nil {
		return out, err
	}
	var errs []error
	for _, g := range gs {
		write := f
		if g.Ref != defaultRef {
			write = nil
		}
		var n int64
		var wrote bool
		err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
			// A graph with no planning to take out isn't locked, so a
			// rewrite doesn't wait on a build of another branch.
			if write == nil {
				var any bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM code_nodes WHERE graph_id = $1 AND file_path = $2)`,
					g.ID, PlanningPath).Scan(&any); err != nil || !any {
					return err
				}
			}
			// A build holds the lock while it ingests: wait a while, then
			// say so (ErrPlanningBusy), to be tried again.
			if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '`+planningLockWait+`'`); err != nil {
				return err
			}
			var err error
			n, wrote, err = writePlanning(ctx, tx, repo, org, name, g.Ref, write)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `SET LOCAL lock_timeout = 0`)
			return err
		})
		if err != nil {
			// The other graphs are still written: a removal in one isn't
			// held up by a failure in another.
			errs = append(errs, fmt.Errorf("planning of %s: %w", g.Ref, lockErr(err)))
			continue
		}
		out.Changed += n
		out.Written = out.Written || wrote
	}
	return out, errors.Join(errs...)
}

// planningLockWait is how long a rewrite waits for a graph's lock.
const planningLockWait = "5s"

// ErrPlanningBusy is a graph whose lock a rewrite waited for in vain.
var ErrPlanningBusy = errors.New("codegraph: the graph is busy")

func lockErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" { // lock_not_available
		return fmt.Errorf("%w: %s", ErrPlanningBusy, pgErr.Message)
	}
	return err
}

// PlanningResolvedBy is the resolved_by edges of the planning file of
// ref's graph, by issue key: what a partial rewrite keeps of the issues
// whose merges it didn't read.
func (s *Service) PlanningResolvedBy(ctx context.Context, p access.Caller, ref GraphRef) (map[string][]Edge, error) {
	if err := requireWrite(p, ref.RepoID); err != nil {
		return nil, err
	}
	out := map[string][]Edge{}
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		rows, err := tx.Query(ctx, `SELECT s.key, d.key, e.provenance, e.confidence
			FROM code_graphs g JOIN code_edges e ON e.graph_id = g.id
			JOIN code_nodes s ON s.id = e.src JOIN code_nodes d ON d.id = e.dst
			WHERE g.repo_id = $1 AND g.ref = $2 AND e.origin_path = $3 AND e.kind = $4`,
			ref.RepoID, ref.Ref, PlanningPath, ResolvedByKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			e := Edge{Kind: ResolvedByKind}
			var conf int16
			if err := rows.Scan(&e.Src, &e.Dst, &e.Provenance, &conf); err != nil {
				return err
			}
			e.Confidence = int(conf)
			out[e.Src] = append(out[e.Src], e)
		}
		return rows.Err()
	})
	return out, err
}

// writePlanning makes the planning file of repo's graph of ref f (none
// when nil), under the graph's lock, counts the rows it changed, and says
// whether the graph now has f.
func writePlanning(ctx context.Context, tx postgres.Tx, repo, org uuid.UUID, name, ref string, f *File) (int64, bool, error) {
	q := tx.Q
	g, err := q.LockCodeGraph(ctx, db.LockCodeGraphParams{RepoID: repo, Ref: ref})
	if err != nil {
		return 0, false, access.MapDBError(err)
	}
	head := deref(g.HeadCommit)
	// A graph with no head under the lock (one being dropped, say) has
	// nothing to hang planning on: it loses any it has.
	if f == nil || head == "" {
		tag, err := tx.Exec(ctx, `DELETE FROM code_nodes WHERE graph_id = $1 AND file_path = $2`, g.ID, PlanningPath)
		return tag.RowsAffected(), false, err
	}
	v, err := validate(IngestInput{RepoID: repo, OrgID: org, Repo: name, Ref: ref, Commit: head, BaseCommit: head,
		Extractor: deref(g.Extractor), Files: []File{*f}})
	if err != nil {
		return 0, false, err
	}
	keep := make([]string, 0, len(f.Nodes))
	for _, n := range f.Nodes {
		if !planningKey(n.Key) {
			return 0, false, invalidf("node %q isn't a planning node", n.Key)
		}
		keep = append(keep, n.Key)
	}
	changed, err := q.DeleteStaleCodeNodes(ctx, db.DeleteStaleCodeNodesParams{GraphID: g.ID, Paths: []string{PlanningPath}, Keep: keep})
	if err != nil {
		return 0, false, access.MapDBError(err)
	}
	// The upsert leaves a node whose content is the same untouched.
	written, err := upsertNodesCounted(ctx, q, org, repo, g.ID, v, nil)
	if err != nil {
		return 0, false, err
	}
	changed += written
	n, err := diffPlanningEdges(ctx, tx, org, repo, g.ID, *f)
	return changed + n, err == nil, err
}

type planningEdge struct {
	src, dst   uuid.UUID
	kind, prov string
	conf       int16
}

// diffPlanningEdges brings the planning file's edges to f's: it deletes
// those that went, updates those whose confidence or provenance changed,
// and inserts those that came. An edge to a key the graph lacks is
// dropped, as an ingest drops it.
func diffPlanningEdges(ctx context.Context, tx postgres.Tx, org, repo, graph uuid.UUID, f File) (int64, error) {
	q := tx.Q
	want := map[string]bool{}
	for _, e := range f.Edges {
		want[e.Src], want[e.Dst] = true, true
	}
	ids := map[string]uuid.UUID{}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	for len(keys) > 0 {
		n := min(len(keys), batchSize)
		rows, err := q.CodeNodeIDsByKey(ctx, db.CodeNodeIDsByKeyParams{GraphID: graph, Keys: keys[:n]})
		if err != nil {
			return 0, access.MapDBError(err)
		}
		for _, r := range rows {
			ids[r.Key] = r.ID
		}
		keys = keys[n:]
	}
	type ident struct {
		src, dst uuid.UUID
		kind     string
	}
	desired := map[ident]planningEdge{}
	for _, e := range f.Edges {
		src, ok1 := ids[e.Src]
		dst, ok2 := ids[e.Dst]
		if !ok1 || !ok2 {
			continue
		}
		desired[ident{src, dst, e.Kind}] = planningEdge{src, dst, e.Kind, e.Provenance, int16(e.Confidence)} // #nosec G115 -- f passed validate, which keeps a confidence within 0-100
	}
	rows, err := tx.Query(ctx, `SELECT id, src, dst, kind, provenance, confidence FROM code_edges
		WHERE graph_id = $1 AND origin_path = $2`, graph, PlanningPath)
	if err != nil {
		return 0, err
	}
	var gone []uuid.UUID
	var upd []uuid.UUID
	var updProv []string
	var updConf []int16
	for rows.Next() {
		var id uuid.UUID
		var e planningEdge
		if err := rows.Scan(&id, &e.src, &e.dst, &e.kind, &e.prov, &e.conf); err != nil {
			rows.Close()
			return 0, err
		}
		k := ident{e.src, e.dst, e.kind}
		d, ok := desired[k]
		switch {
		case !ok:
			gone = append(gone, id)
		case d.prov != e.prov || d.conf != e.conf:
			upd, updProv, updConf = append(upd, id), append(updProv, d.prov), append(updConf, d.conf)
			delete(desired, k)
		default:
			delete(desired, k)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var changed int64
	if len(gone) > 0 {
		tag, err := tx.Exec(ctx, `DELETE FROM code_edges WHERE graph_id = $1 AND id = ANY($2::uuid[])`, graph, gone)
		if err != nil {
			return 0, err
		}
		changed += tag.RowsAffected()
	}
	if len(upd) > 0 {
		tag, err := tx.Exec(ctx, `UPDATE code_edges e SET provenance = u.prov, confidence = u.conf
			FROM (SELECT unnest($2::uuid[]) AS id, unnest($3::text[]) AS prov, unnest($4::smallint[]) AS conf) u
			WHERE e.graph_id = $1 AND e.id = u.id`, graph, upd, updProv, updConf)
		if err != nil {
			return 0, err
		}
		changed += tag.RowsAffected()
	}
	add := make([]planningEdge, 0, len(desired))
	for _, e := range desired {
		add = append(add, e)
	}
	// In a stable order, so a rewrite's inserts are deterministic.
	slices.SortFunc(add, func(a, b planningEdge) int {
		if c := strings.Compare(a.src.String(), b.src.String()); c != 0 {
			return c
		}
		if c := strings.Compare(a.dst.String(), b.dst.String()); c != 0 {
			return c
		}
		return strings.Compare(a.kind, b.kind)
	})
	for len(add) > 0 {
		n := min(len(add), batchSize)
		b := db.InsertCodeEdgesParams{OrgID: org, RepoID: repo, GraphID: graph}
		for _, e := range add[:n] {
			b.Srcs, b.Dsts, b.Kinds = append(b.Srcs, e.src), append(b.Dsts, e.dst), append(b.Kinds, e.kind)
			b.Provenances, b.Confidences = append(b.Provenances, e.prov), append(b.Confidences, e.conf)
			b.OriginPaths, b.Lines = append(b.OriginPaths, PlanningPath), append(b.Lines, 0)
		}
		written, err := q.InsertCodeEdges(ctx, b)
		if err != nil {
			return 0, access.MapDBError(err)
		}
		changed += int64(len(written))
		add = add[n:]
	}
	return changed, nil
}

// PlanningIssue is an issue node as the planning reads show it, to one
// caller: the projects it is in are those the caller may read.
type PlanningIssue struct {
	Key         string         `json:"key"`
	Number      int64          `json:"number"`
	Title       string         `json:"title"`
	State       string         `json:"state"`
	StateReason string         `json:"state_reason,omitempty"`
	Type        string         `json:"type,omitempty"`
	Labels      []string       `json:"labels,omitempty"`
	Fields      map[string]any `json:"fields,omitempty"`
	// Blocked says an open issue blocks it, of those the graph has or
	// names.
	Blocked bool `json:"blocked,omitempty"`
	// Parent, BlockedBy, Blocking and Related name issues of other repos
	// of the owner, by owner/repo#N; links within the repo are edges.
	Parent    *IssueRef      `json:"parent,omitempty"`
	BlockedBy []IssueRef     `json:"blocked_by,omitempty"`
	Blocking  []IssueRef     `json:"blocking,omitempty"`
	Related   []IssueRef     `json:"related,omitempty"`
	Projects  []IssueProject `json:"projects,omitempty"`
}

// IssueRef names an issue: Number in the same repo, or Ref
// (owner/repo#N) in another.
type IssueRef struct {
	Number int64  `json:"number,omitempty"`
	Ref    string `json:"ref,omitempty"`
	State  string `json:"state,omitempty"`
}

// IssueProject is a project an issue is in, with its status there and the
// iterations it is in.
type IssueProject struct {
	ProjectID  string           `json:"project_id"`
	Project    string           `json:"project"` // owner/N
	Title      string           `json:"title"`
	Status     string           `json:"status,omitempty"`
	Iterations []IssueIteration `json:"iterations,omitempty"`
}

// IssueIteration is an iteration of a project's iteration field.
type IssueIteration struct {
	Field     string `json:"field"`
	Title     string `json:"title"`
	StartDate string `json:"start_date,omitempty"`
	Duration  int    `json:"duration,omitempty"`
}

// planningIssue reads an issue node's attributes for p: every project p
// may not read is dropped. It is the only reader of those attributes.
func planningIssue(n db.CodeNode, p access.Caller) PlanningIssue {
	var out PlanningIssue
	_ = json.Unmarshal(n.Attrs, &out)
	out.Key, out.Title = n.Key, n.Name
	out.Projects = slices.DeleteFunc(out.Projects, func(j IssueProject) bool {
		id, err := uuid.Parse(j.ProjectID)
		return err != nil || !p.CanReadProject(id)
	})
	if len(out.Projects) == 0 {
		out.Projects = nil
	}
	return out
}

// IssueTouch is an issue whose merged pull requests changed code, with
// what of it they changed. Via, when set, is the sub-issue (of the same
// repo) whose pull requests did: the issue is its parent, or further up.
type IssueTouch struct {
	Issue   PlanningIssue `json:"issue"`
	Via     int64         `json:"via,omitempty"`
	Code    []CodeTouch   `json:"code"`
	Blocker []IssueRef    `json:"blockers,omitempty"`
	// Blocks are the open issues of the repo it blocks.
	Blocks []IssueRef `json:"blocks,omitempty"`
}

// CodeTouch is a node a resolved_by edge reaches, and its confidence.
type CodeTouch struct {
	Node       NodeView `json:"node"`
	Confidence int      `json:"confidence"`
	// Via is the sub-issue whose edge it is, when not the issue's own.
	Via int64 `json:"via,omitempty"`
}

// Issue states the planning reads filter on.
const (
	IssueStateOpen   = "open"
	IssueStateClosed = "closed"
	IssueStateAll    = "all"
)

func validIssueState(state string) (string, error) {
	switch state {
	case "":
		return IssueStateAll, nil
	case IssueStateOpen, IssueStateClosed, IssueStateAll:
		return state, nil
	}
	return "", invalidf("state is open, closed or all")
}

// IssuesTouching is issues_touching(node): the issues whose merged pull
// requests changed the node, or (for a file) a declaration in it, or (for
// a declaration) one inside it, strongest first, with their parents up the
// tree (Via names the sub-issue). state is open, closed or all.
func (s *Service) IssuesTouching(ctx context.Context, p access.Caller, ref GraphRef, sel, state string, limit int) (Graph, NodeView, []IssueTouch, error) {
	state, err := validIssueState(state)
	if err != nil {
		return Graph{}, NodeView{}, nil, err
	}
	limit = clamp(limit, DefaultLimit, MaxLimit)
	var root NodeView
	var out []IssueTouch
	g, err := s.read(ctx, p, ref, func(q *db.Queries, tx pgx.Tx, g Graph) error {
		n, err := resolveNode(ctx, q, g.ID, sel)
		if err != nil {
			return err
		}
		root = nodeView(n, true)
		targets, err := within(ctx, tx, g.ID, n)
		if err != nil {
			return err
		}
		out, err = touching(ctx, q, tx, g.ID, p, targets, state, limit)
		return err
	})
	return g, root, out, err
}

// BlockedNear is blocked_near(paths): the open issues whose merged pull
// requests changed the paths, or whose sub-issues' did, that an open issue
// blocks or that block an open issue, with those issues.
func (s *Service) BlockedNear(ctx context.Context, p access.Caller, ref GraphRef, paths []string, limit int) (Graph, []IssueTouch, error) {
	if len(paths) == 0 {
		return Graph{}, nil, invalidf("path is required")
	}
	if len(paths) > maxPlanningPaths {
		return Graph{}, nil, invalidf("at most %d paths", maxPlanningPaths)
	}
	limit = clamp(limit, DefaultLimit, MaxLimit)
	var out []IssueTouch
	g, err := s.read(ctx, p, ref, func(q *db.Queries, tx pgx.Tx, g Graph) error {
		rows, err := tx.Query(ctx, `SELECT id FROM code_nodes WHERE graph_id = $1 AND file_path = ANY($2::text[])
			AND file_path <> $3`, g.ID, paths, PlanningPath)
		if err != nil {
			return err
		}
		targets, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		all, err := touching(ctx, q, tx, g.ID, p, targets, IssueStateOpen, MaxLimit)
		if err != nil {
			return err
		}
		for _, t := range all {
			if len(t.Blocker) > 0 || len(t.Blocks) > 0 || t.Issue.Blocked {
				out = append(out, t)
			}
			if len(out) == limit {
				break
			}
		}
		return nil
	})
	return g, out, err
}

// IssueCode is code_of(issue): the files and symbols the issue's merged
// pull requests changed, and its sub-issues' (Via), strongest first.
func (s *Service) IssueCode(ctx context.Context, p access.Caller, ref GraphRef, number int64, limit int) (Graph, IssueTouch, error) {
	limit = clamp(limit, DefaultLimit, MaxLimit)
	var out IssueTouch
	g, err := s.read(ctx, p, ref, func(q *db.Queries, tx pgx.Tx, g Graph) error {
		n, err := q.GetCodeNodeByKey(ctx, db.GetCodeNodeByKeyParams{GraphID: g.ID, Key: IssueKey(number)})
		if err != nil {
			return access.MapDBError(err)
		}
		if n.FilePath != PlanningPath || n.Kind != IssueKind {
			return access.ErrNotFound
		}
		out.Issue = planningIssue(n, p)
		// The issue and its sub-issues, each with the child it came through.
		via := map[uuid.UUID]uuid.UUID{n.ID: n.ID}
		level := []uuid.UUID{n.ID}
		for d := 0; d < maxIssueDepth && len(level) > 0; d++ {
			rows, err := tx.Query(ctx, `SELECT src FROM code_edges WHERE graph_id = $1 AND kind = $2 AND origin_path = $3
				AND dst = ANY($4::uuid[])`, g.ID, ChildOfKind, PlanningPath, level)
			if err != nil {
				return err
			}
			kids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil {
				return err
			}
			level = level[:0]
			for _, k := range kids {
				if _, seen := via[k]; !seen {
					via[k] = k
					level = append(level, k)
				}
			}
		}
		issues := make([]uuid.UUID, 0, len(via))
		for id := range via {
			issues = append(issues, id)
		}
		rows, err := tx.Query(ctx, `SELECT src, dst, confidence FROM code_edges WHERE graph_id = $1 AND kind = $2
			AND origin_path = $3 AND src = ANY($4::uuid[])`, g.ID, ResolvedByKind, PlanningPath, issues)
		if err != nil {
			return err
		}
		type hit struct {
			src, dst uuid.UUID
			conf     int16
		}
		hits, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (hit, error) {
			var h hit
			return h, r.Scan(&h.src, &h.dst, &h.conf)
		})
		if err != nil {
			return err
		}
		ids := []uuid.UUID{}
		for _, h := range hits {
			ids = append(ids, h.src, h.dst)
		}
		nodes, err := q.CodeNodesByID(ctx, ids)
		if err != nil {
			return err
		}
		byID := map[uuid.UUID]db.CodeNode{}
		for _, x := range nodes {
			byID[x.ID] = x
		}
		best := map[uuid.UUID]int{}
		for _, h := range hits {
			dst, ok := byID[h.dst]
			if !ok {
				continue
			}
			c := CodeTouch{Node: nodeView(dst, true), Confidence: int(h.conf)}
			if h.src != n.ID {
				c.Via = issueNumber(byID[h.src])
			}
			if i, seen := best[h.dst]; seen {
				if c.Confidence > out.Code[i].Confidence || c.Confidence == out.Code[i].Confidence && c.Via == 0 {
					out.Code[i] = c
				}
				continue
			}
			best[h.dst] = len(out.Code)
			out.Code = append(out.Code, c)
		}
		sortTouches(out.Code)
		if len(out.Code) > limit {
			out.Code = out.Code[:limit]
		}
		return nil
	})
	if out.Code == nil {
		out.Code = []CodeTouch{}
	}
	return g, out, err
}

func sortTouches(cs []CodeTouch) {
	slices.SortStableFunc(cs, func(a, b CodeTouch) int {
		if a.Confidence != b.Confidence {
			return b.Confidence - a.Confidence
		}
		return strings.Compare(a.Node.Key, b.Node.Key)
	})
}

func issueNumber(n db.CodeNode) int64 {
	var a struct {
		Number int64 `json:"number"`
	}
	_ = json.Unmarshal(n.Attrs, &a)
	return a.Number
}

// within is n's id, and for a file the ids of every node in it, for a
// declaration those of the declarations inside it.
func within(ctx context.Context, tx pgx.Tx, graph uuid.UUID, n db.CodeNode) ([]uuid.UUID, error) {
	if n.FilePath == PlanningPath {
		return []uuid.UUID{n.ID}, nil
	}
	var rows pgx.Rows
	var err error
	switch {
	case n.Kind == "file":
		rows, err = tx.Query(ctx, `SELECT id FROM code_nodes WHERE graph_id = $1 AND file_path = $2`, graph, n.FilePath)
	case n.StartLine != nil && n.EndLine != nil && *n.StartLine > 0:
		rows, err = tx.Query(ctx, `SELECT id FROM code_nodes WHERE graph_id = $1 AND file_path = $2
			AND (id = $3 OR (start_line >= $4 AND end_line <= $5 AND kind <> 'file'))`, graph, n.FilePath, n.ID, *n.StartLine, *n.EndLine)
	default:
		return []uuid.UUID{n.ID}, nil
	}
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// touching is the issues whose resolved_by edges reach targets, and their
// parents up the tree, in state, at most limit: strongest first, then by
// number, newest first. Each has its blockers and the issues it blocks,
// those open.
func touching(ctx context.Context, q *db.Queries, tx pgx.Tx, graph uuid.UUID, p access.Caller, targets []uuid.UUID,
	state string, limit int) ([]IssueTouch, error) {
	out := []IssueTouch{}
	if len(targets) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT src, dst, confidence FROM code_edges WHERE graph_id = $1 AND kind = $2
		AND origin_path = $3 AND dst = ANY($4::uuid[])`, graph, ResolvedByKind, PlanningPath, targets)
	if err != nil {
		return nil, err
	}
	type hit struct {
		src, dst uuid.UUID
		conf     int16
	}
	hits, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (hit, error) {
		var h hit
		return h, r.Scan(&h.src, &h.dst, &h.conf)
	})
	if err != nil || len(hits) == 0 {
		return out, err
	}
	// Each issue reached, and the issue it was reached through: itself,
	// or the sub-issue whose edge it is.
	type reach struct {
		via   uuid.UUID
		code  map[uuid.UUID]int
		depth int
	}
	reached := map[uuid.UUID]*reach{}
	var order []uuid.UUID
	for _, h := range hits {
		r := reached[h.src]
		if r == nil {
			r = &reach{via: h.src, code: map[uuid.UUID]int{}}
			reached[h.src] = r
			order = append(order, h.src)
		}
		r.code[h.dst] = max(r.code[h.dst], int(h.conf))
	}
	level := slices.Clone(order)
	for d := 1; d <= maxIssueDepth && len(level) > 0; d++ {
		rows, err := tx.Query(ctx, `SELECT src, dst FROM code_edges WHERE graph_id = $1 AND kind = $2 AND origin_path = $3
			AND src = ANY($4::uuid[])`, graph, ChildOfKind, PlanningPath, level)
		if err != nil {
			return nil, err
		}
		ups, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]uuid.UUID, error) {
			var e [2]uuid.UUID
			return e, r.Scan(&e[0], &e[1])
		})
		if err != nil {
			return nil, err
		}
		level = level[:0]
		for _, e := range ups {
			if reached[e[1]] != nil {
				continue
			}
			child := reached[e[0]]
			reached[e[1]] = &reach{via: child.via, code: child.code, depth: d}
			order = append(order, e[1])
			level = append(level, e[1])
		}
	}
	// Blockers and blocked, among the repo's issues.
	rows, err = tx.Query(ctx, `SELECT src, dst FROM code_edges WHERE graph_id = $1 AND kind = $2 AND origin_path = $3
		AND (src = ANY($4::uuid[]) OR dst = ANY($4::uuid[]))`, graph, BlocksKind, PlanningPath, order)
	if err != nil {
		return nil, err
	}
	blocks, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]uuid.UUID, error) {
		var e [2]uuid.UUID
		return e, r.Scan(&e[0], &e[1])
	})
	if err != nil {
		return nil, err
	}
	ids := slices.Clone(order)
	for _, h := range hits {
		ids = append(ids, h.dst)
	}
	for _, e := range blocks {
		ids = append(ids, e[0], e[1])
	}
	nodes, err := q.CodeNodesByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := map[uuid.UUID]db.CodeNode{}
	for _, n := range nodes {
		byID[n.ID] = n
	}
	issueOf := map[uuid.UUID]PlanningIssue{}
	issue := func(id uuid.UUID) (PlanningIssue, bool) {
		if is, ok := issueOf[id]; ok {
			return is, true
		}
		n, ok := byID[id]
		if !ok || n.FilePath != PlanningPath || n.Kind != IssueKind {
			return PlanningIssue{}, false
		}
		is := planningIssue(n, p)
		issueOf[id] = is
		return is, true
	}
	for _, id := range order {
		is, ok := issue(id)
		if !ok || state != IssueStateAll && is.State != state {
			continue
		}
		r := reached[id]
		t := IssueTouch{Issue: is, Code: []CodeTouch{}}
		if r.via != id {
			v, _ := issue(r.via)
			t.Via = v.Number
		}
		for dst, conf := range r.code {
			if n, ok := byID[dst]; ok {
				t.Code = append(t.Code, CodeTouch{Node: nodeView(n, true), Confidence: conf})
			}
		}
		sortTouches(t.Code)
		for _, e := range blocks {
			switch id {
			case e[1]:
				if b, ok := issue(e[0]); ok && b.State == IssueStateOpen {
					t.Blocker = append(t.Blocker, IssueRef{Number: b.Number, State: b.State})
				}
			case e[0]:
				if b, ok := issue(e[1]); ok && b.State == IssueStateOpen {
					t.Blocks = append(t.Blocks, IssueRef{Number: b.Number, State: b.State})
				}
			}
		}
		for _, b := range is.BlockedBy {
			if b.State == IssueStateOpen {
				t.Blocker = append(t.Blocker, b)
			}
		}
		for _, b := range is.Blocking {
			if b.State == IssueStateOpen {
				t.Blocks = append(t.Blocks, b)
			}
		}
		out = append(out, t)
	}
	best := func(t IssueTouch) int {
		if len(t.Code) == 0 {
			return 0
		}
		return t.Code[0].Confidence
	}
	slices.SortStableFunc(out, func(a, b IssueTouch) int {
		if x, y := best(a), best(b); x != y {
			return y - x
		}
		if (a.Via == 0) != (b.Via == 0) {
			if a.Via == 0 {
				return -1
			}
			return 1
		}
		return int(b.Issue.Number - a.Issue.Number)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
