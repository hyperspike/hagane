package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
)

// Graph reads the code graphs Hagane keeps for branch heads
// (docs/design/s5-graph.md). The handlers authorize the request first, as
// for any repo read; the implementation opens the graph database's
// transaction with the repo in the caller's read grants (§1.3).
//
// Until G4 wires internal/codeboard/codegraph in behind it, a deployment
// has no Graph and every branch answers ErrNoGraph; FakeGraph drives the
// handlers and the SPA.
type Graph interface {
	// Report is the branch's graph report (codegraph.Service.GraphReport).
	Report(ctx context.Context, repo RepoKey, branch string) (api.GraphReport, error)
	// Node is one node by key and up to limit edges each way
	// (codegraph.Service.Node), or ErrNoNode.
	Node(ctx context.Context, repo RepoKey, branch, key string, limit int) (api.GraphNodeDetail, error)
}

var (
	// ErrNoGraph is a branch with no code graph: none has been built for
	// it yet, or the deployment doesn't build graphs.
	ErrNoGraph = errors.New("no code graph")
	// ErrNoNode is a key the branch's graph doesn't have.
	ErrNoNode = errors.New("no such node")
)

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
	switch {
	case errors.Is(err, ErrNoGraph):
		return noGraph(branch)
	case errors.Is(err, ErrNoNode):
		return problem(http.StatusNotFound, "not_found", "The graph of "+branch+" has no such node. Keys belong to one branch's graph.")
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
	rep, err := s.graph.Report(ctx, r.key(), branch)
	if err != nil {
		return nil, graphError(err, branch)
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
	d, err := s.graph.Node(ctx, r.key(), branch, req.Key, limit)
	if err != nil {
		return nil, graphError(err, branch)
	}
	etag, same, err := graphETag("graph-node", d, p.IfNoneMatch)
	if err != nil || same {
		return api.GetGraphNode304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.GetGraphNode200JSONResponse{Body: d, Headers: api.GetGraphNode200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}
