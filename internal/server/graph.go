package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
)

// Graph reads the code graphs Hagane keeps for branch heads
// (docs/design/s5-graph.md). The handlers authorize the request first, as
// for any repo read; the implementation opens the graph database's
// transaction with the repo in the caller's read grants (§1.3).
//
// internal/graphsvc implements it over internal/codeboard/codegraph; a
// deployment without a graph database has no Graph, and every branch
// answers ErrNoGraph. FakeGraph drives the handlers' tests and the SPA's
// development server.
type Graph interface {
	// Report is the branch's graph report (codegraph.Service.GraphReport).
	// Report is the branch's report, with its Markdown when markdown.
	Report(ctx context.Context, repo GraphRepo, branch string, markdown bool) (api.GraphReport, error)
	// Node is one node by key and up to limit edges each way
	// (codegraph.Service.Node), or ErrNoNode.
	// Node is one node with up to p.Limit edges each way: p.Ref is the
	// branch, resolved, and p.Limit set. p.Dependency, when set, names a
	// dependency version's graph to read instead.
	Node(ctx context.Context, repo GraphRepo, key string, p api.GetGraphNodeParams) (api.GraphNodeDetail, error)
	// Impact is what a change does to the base branch's graph
	// (codegraph.Service.Impact): ErrNoGraph when the base has none.
	Impact(ctx context.Context, repo GraphRepo, in GraphImpactInput) (api.GraphImpact, error)
	GraphReads
	GraphFindings
	GraphSearch
}

// GraphRepo is the repo a graph read is about, as the handler authorized
// it: the Graph grants the caller this repo alone, whatever else they may
// read, so a graph query can't reach past the request (§1.3).
type GraphRepo struct {
	RepoKey
	OrgID string
	// Caller is the principal reading: a user, bot or agent; CallerKind
	// says which. "" for an anonymous reader of a public repo.
	Caller, CallerKind string
	// Findings: the caller holds repo.findings.read, so the node and
	// report reads show findings too.
	Findings bool
	// Planning: the caller holds repo.issues.read, so it reads the
	// branch's planning file (issues and projects, planning.md §6), and
	// of that the part of the projects in Projects (their ids). The graph
	// database shows nothing else of it (codeboard 00069).
	Planning bool
	Projects []string
	// DefaultBranch is the repo's: only its graph has a planning file,
	// and only its graph's reads see one.
	DefaultBranch string
}

// graphRepo is r as its graph reads name it, for the request's caller.
func graphRepo(ctx context.Context, r *repoRow) GraphRepo {
	perms := viewerPermissions(ctx)
	g := GraphRepo{RepoKey: r.key(), OrgID: r.OrgID, Findings: slices.Contains(perms, "repo.findings.read"),
		Planning: slices.Contains(perms, "repo.issues.read"), DefaultBranch: r.DefaultBranch}
	if g.Planning {
		g.Projects = readableProjects(ctx, r.ID)
	}
	if p := principalFrom(ctx); p != nil {
		g.Caller, g.CallerKind = p.ID, p.Kind
	}
	return g
}

// GraphImpactInput names a change: the branch it merges into, its own
// branch when that is in the same repo (its graph is compared with the
// base's when it has one), and the paths it changes.
type GraphImpactInput struct {
	Base, Head string
	Files      []string
}

var (
	// ErrNoGraph is a branch with no code graph: none has been built for
	// it yet, or the deployment doesn't build graphs.
	ErrNoGraph = errors.New("no code graph")
	// ErrNoNode is a key the branch's graph doesn't have.
	ErrNoNode = errors.New("no such node")
)

// NoGraphError is ErrNoGraph for a branch other than the one a read
// names first, such as a comparison's head.
type NoGraphError struct{ Branch string }

func (e *NoGraphError) Error() string        { return "no code graph for " + e.Branch }
func (e *NoGraphError) Is(target error) bool { return target == ErrNoGraph }

// GraphInvalid is a graph read refused as asked: a name that matches
// several nodes, or a change with neither files nor a head graph. Msg says
// how to ask instead, and is the problem's detail (400).
type GraphInvalid struct{ Msg string }

func (e *GraphInvalid) Error() string { return e.Msg }

// GraphNotFound is something a graph read names that the graph doesn't
// have, or can't show: a community number, a node's source. Msg is the
// problem's detail (404).
type GraphNotFound struct{ Msg string }

func (e *GraphNotFound) Error() string { return e.Msg }

const (
	graphNodeLimit    = 50
	graphNodeLimitMax = 200
)

func noGraph(branch string) *Problem {
	return problem(http.StatusNotFound, "graph_not_built", "The branch "+branch+" has no code graph yet. Graphs are built after a push.")
}

// graphBranch is the branch a graph read names: ref without refs/heads/,
// or the repo's default branch.
func graphBranch(r *repoRow, ref string) (string, error) {
	branch := strings.TrimPrefix(ref, "refs/heads/")
	if branch == "" {
		branch = r.DefaultBranch
	}
	if !validBranch(branch) {
		return "", invalid("ref", "not a branch name")
	}
	return branch, nil
}

// graphError maps the Graph's errors onto problems.
func graphError(err error, branch string) error {
	if ng := (*NoGraphError)(nil); errors.As(err, &ng) {
		return noGraph(ng.Branch)
	}
	switch {
	case errors.Is(err, ErrNoGraph):
		return noGraph(branch)
	case errors.Is(err, ErrNoNode):
		return problem(http.StatusNotFound, "not_found", "The graph of "+branch+" has no such node. Keys belong to one branch's graph.")
	}
	if inv := (*GraphInvalid)(nil); errors.As(err, &inv) {
		return problem(http.StatusBadRequest, "invalid_request", inv.Msg)
	}
	if nf := (*GraphNotFound)(nil); errors.As(err, &nf) {
		return problem(http.StatusNotFound, "not_found", nf.Msg)
	}
	return err
}

// graphETag is a digest of a graph read's body: a stored report and one
// built per request revalidate the same way, and a 304 still costs the
// read, but not the transfer. ok says ifNoneMatch holds it.
func graphETag(op string, body any, ifNoneMatch string) (etag string, ok bool, err error) {
	b, err := json.Marshal(body)
	if err != nil {
		return "", false, err
	}
	etag = `"r.` + digest(op, string(b)) + `"`
	for _, t := range strings.Split(ifNoneMatch, ",") {
		if strings.TrimSpace(t) == etag {
			return etag, true, nil
		}
	}
	return etag, false, nil
}

// GetGraphReport answers the repo's Graph tab.
func (s *Server) GetGraphReport(ctx context.Context, req api.GetGraphReportRequestObject) (api.GetGraphReportResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	branch, err := graphBranch(r, p.Ref)
	if err != nil {
		return nil, err
	}
	if s.graph == nil {
		return nil, noGraph(branch)
	}
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	op := "graph-report"
	if p.Markdown {
		op = "graph-report-markdown"
	}
	if err := graphHidden(hid, op, &struct{}{}, nil); err != nil {
		return nil, err
	}
	rep, err := s.graph.Report(ctx, graphRepo(ctx, r), branch, p.Markdown)
	if err != nil {
		return nil, graphError(err, branch)
	}
	if err := graphHidden(hid, op, &rep, s.graphFiles(ctx, graphRepo(ctx, r), branch)); err != nil {
		return nil, err
	}
	etag, same, err := graphETag("graph-report", rep, p.IfNoneMatch)
	if err != nil || same {
		return api.GetGraphReport304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.GetGraphReport200JSONResponse{Body: rep, Headers: api.GetGraphReport200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// GetGraphNode answers a symbol page.
func (s *Server) GetGraphNode(ctx context.Context, req api.GetGraphNodeRequestObject) (api.GetGraphNodeResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	branch, err := graphBranch(r, p.Ref)
	if err != nil {
		return nil, err
	}
	limit := p.Limit
	if limit <= 0 {
		limit = graphNodeLimit
	}
	limit = min(limit, graphNodeLimitMax)
	if s.graph == nil {
		return nil, noGraph(branch)
	}
	p.Ref, p.Limit = branch, limit
	d, err := s.graph.Node(ctx, graphRepo(ctx, r), req.Key, p)
	if err != nil {
		return nil, graphError(err, branch)
	}
	if hid, err := s.hidden(ctx); err != nil {
		return nil, err
	} else if err := graphHidden(hid, "graph-node", &d, s.graphFiles(ctx, graphRepo(ctx, r), branch)); err != nil {
		return nil, err
	}
	etag, same, err := graphETag("graph-node", d, p.IfNoneMatch)
	if err != nil || same {
		return api.GetGraphNode304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.GetGraphNode200JSONResponse{Body: d, Headers: api.GetGraphNode200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// maxImpactFiles bounds the paths a pull request's impact is asked about,
// as codegraph.MaxImpactFiles does; compareFilesPage is how many a
// CompareFiles call reads at once.
const (
	maxImpactFiles   = 3000
	compareFilesPage = 300
)

// GetPullImpact answers a pull request's Impact panel. It shows the code's
// structure, so the operation needs repo.contents.read, and being about a
// pull request, this needs repo.pulls.read too.
func (s *Server) GetPullImpact(ctx context.Context, req api.GetPullImpactRequestObject) (api.GetPullImpactResponseObject, error) {
	sc := s.issueScope(ctx)
	if !sc.has("repo.pulls.read") {
		return nil, noPull(req.Number)
	}
	pr, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	in := GraphImpactInput{Base: pr.Base.Ref}
	if !pr.Head.CrossRepo && pr.Head.Sha != "" {
		in.Head = pr.Head.Ref
	}
	if s.graph == nil {
		return nil, noGraph(in.Base)
	}
	if in.Files, err = s.pullPaths(ctx, sc.repo.key(), pr); err != nil {
		return nil, err
	}
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	in.Files = slices.DeleteFunc(in.Files, hid.Hidden)
	im, err := s.graph.Impact(ctx, graphRepo(ctx, sc.repo), in)
	if err != nil {
		return nil, graphError(err, in.Base)
	}
	if err := graphHidden(hid, "pull-impact", &im, s.graphFiles(ctx, graphRepo(ctx, sc.repo), in.Base)); err != nil {
		return nil, err
	}
	etag, same, err := graphETag("pull-impact", im, req.Params.IfNoneMatch)
	if err != nil || same {
		return api.GetPullImpact304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.GetPullImpact200JSONResponse{Body: im, Headers: api.GetPullImpact200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// pullPaths are the paths a pull request changes, from its merge base
// to its head (or the commit that merged it), with the old side of a
// rename: the base graph knows a file by its old name.
func (s *Server) pullPaths(ctx context.Context, repo RepoKey, pr api.Pull) ([]string, error) {
	head := pr.Head.Sha
	if head == "" {
		head = pr.MergeCommitSha
	}
	if head == "" || pr.MergeBaseSha == "" {
		return nil, nil
	}
	var paths []string
	for offset := 0; len(paths) < maxImpactFiles; {
		files, total, _, err := s.git.CompareFiles(ctx, repo, pr.MergeBaseSha, head, offset, compareFilesPage)
		if err != nil {
			return nil, gitError(err)
		}
		for _, f := range files {
			paths = append(paths, f.Path)
			if f.OldPath != "" && f.OldPath != f.Path {
				paths = append(paths, f.OldPath)
			}
		}
		offset += len(files)
		if len(files) == 0 || offset >= total {
			break
		}
	}
	return paths[:min(len(paths), maxImpactFiles)], nil
}

// GraphBuild is one branch's graph to build: the graph of Repo's Branch,
// extracted from Commit (docs/design/s5-graph.md, G5).
type GraphBuild struct {
	Repo   GraphRepo
	Name   string // the repo's name, as its graph is labelled
	Branch string
	Commit string
}

// GraphBuilt is what a build did.
type GraphBuilt struct {
	// Skipped says the graph was at Commit already, from this extractor.
	Skipped  bool
	Files    int
	Nodes    int
	Warnings int
	// Full says the ingest replaced the whole graph; Ingested counts the
	// files it wrote or removed.
	Full     bool
	Ingested int
	// Moved are the repo's other branches whose graphs the build removed,
	// because the repo had moved to another org: they're to build again.
	Moved []string
}

// GraphBuilder builds branches' graphs from their trees. Only the graph
// builder writes graphs: clients don't upload them (§1.2).
type GraphBuilder interface {
	Build(ctx context.Context, b GraphBuild) (GraphBuilt, error)
	// WritePlanning rewrites the repo's planning files alone: the default
	// branch graph's, and any other's goes. Written is false when the
	// default branch has no graph yet.
	WritePlanning(ctx context.Context, b GraphPlanningBuild) (GraphPlanningWritten, error)
	// DropBranch empties a deleted branch's graph; none is no error.
	DropBranch(ctx context.Context, repo GraphRepo, branch string) error
}
