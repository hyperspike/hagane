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
	// Report is the branch's graph report (codegraph.Service.GraphReport),
	// or ErrNoGraph when the branch has no graph yet.
	Report(ctx context.Context, repo RepoKey, branch string) (api.GraphReport, error)
}

// ErrNoGraph is a branch with no code graph: none has been built for it
// yet, or the deployment doesn't build graphs.
var ErrNoGraph = errors.New("no code graph")

func noGraph(branch string) *Problem {
	return problem(http.StatusNotFound, "graph_not_built", "The branch "+branch+" has no code graph yet. Graphs are built after a push.")
}

// GetGraphReport answers the repo's Graph tab. The ETag is a digest of the
// report itself: a stored report and one built per request revalidate the
// same way, and a 304 still costs the read, but not the transfer.
func (s *Server) GetGraphReport(ctx context.Context, req api.GetGraphReportRequestObject) (api.GetGraphReportResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	branch := strings.TrimPrefix(p.Ref, "refs/heads/")
	if branch == "" {
		branch = r.DefaultBranch
	}
	if !validBranch(branch) {
		return nil, invalid("ref", "not a branch name")
	}
	if s.graph == nil {
		return nil, noGraph(branch)
	}
	rep, err := s.graph.Report(ctx, r.key(), branch)
	if errors.Is(err, ErrNoGraph) {
		return nil, noGraph(branch)
	}
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(rep)
	if err != nil {
		return nil, err
	}
	etag := `"r.` + digest("graph-report", string(body)) + `"`
	for _, t := range strings.Split(p.IfNoneMatch, ",") {
		if strings.TrimSpace(t) == etag {
			return api.GetGraphReport304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, nil
		}
	}
	return api.GetGraphReport200JSONResponse{Body: rep, Headers: api.GetGraphReport200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}
