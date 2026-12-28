package server

import (
	"context"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strconv"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/sbom"
)

// GraphReads are the graph's navigation reads, one per MCP tool agents
// explore code with (Codeboard's graph tools, docs/design/s5-graph.md §3).
// p.Ref is the branch, resolved by the handler: never empty.
type GraphReads interface {
	// Branches are the repo's branches with a graph.
	Branches(ctx context.Context, repo GraphRepo) (api.GraphBranchList, error)
	Find(ctx context.Context, repo GraphRepo, p api.FindGraphNodesParams) (api.GraphNodeList, error)
	Neighbors(ctx context.Context, repo GraphRepo, key string, p api.ListGraphNeighborsParams) (api.GraphNeighborList, error)
	Traverse(ctx context.Context, repo GraphRepo, key string, p api.TraverseGraphParams) (api.GraphSubgraph, error)
	Path(ctx context.Context, repo GraphRepo, p api.FindGraphPathParams) (api.GraphPath, error)
	Dependents(ctx context.Context, repo GraphRepo, key string, p api.ListGraphDependentsParams) (api.GraphDependents, error)
	Hubs(ctx context.Context, repo GraphRepo, p api.ListGraphHubsParams) (api.GraphNodeList, error)
	Communities(ctx context.Context, repo GraphRepo, p api.ListGraphCommunitiesParams) (api.GraphCommunityList, error)
	Community(ctx context.Context, repo GraphRepo, id int, p api.GetGraphCommunityParams) (api.GraphCommunityDetail, error)
	Cycles(ctx context.Context, repo GraphRepo, p api.ListGraphCyclesParams) (api.GraphCycleList, error)
	Query(ctx context.Context, repo GraphRepo, p api.QueryGraphParams) (api.GraphQueryResult, error)
	Source(ctx context.Context, repo GraphRepo, key string, p api.GetGraphSourceParams) (api.GraphSource, error)
	Lookup(ctx context.Context, repo GraphRepo, p api.LookupGraphParams) (api.GraphLookup, error)
	Rules(ctx context.Context, repo GraphRepo, p api.CheckGraphRulesParams) (api.GraphRules, error)
	// Compare and BranchImpact have p.Base resolved, as the others p.Ref.
	Compare(ctx context.Context, repo GraphRepo, p api.CompareGraphBranchesParams) (api.GraphCompare, error)
	BranchImpact(ctx context.Context, repo GraphRepo, p api.GetGraphImpactParams) (api.GraphImpact, error)
	// UpgradeImpact and Advisories read the dependency graphs too.
	UpgradeImpact(ctx context.Context, repo GraphRepo, p api.GetGraphUpgradeImpactParams) (api.GraphUpgradeImpact, error)
	Advisories(ctx context.Context, repo GraphRepo, p api.ListGraphAdvisoriesParams) (api.GraphAdvisories, error)
	// SBOM is the branch's dependencies, for getGraphSBOM to render.
	SBOM(ctx context.Context, repo GraphRepo, ref string) (sbom.Doc, error)
	// Layout and CommunityLinks are for drawing the whole graph.
	Layout(ctx context.Context, repo GraphRepo, p api.GetGraphLayoutParams) (api.GraphLayout, error)
	CommunityLinks(ctx context.Context, repo GraphRepo, p api.GetGraphCommunityLinksParams) (api.GraphCommunityLinks, error)
	// Export streams the branch's graph in p.Format. It calls start, with
	// the file's name, once the graph is found and before writing any of
	// it, and writes to what start returns; an error before then is the
	// request's.
	Export(ctx context.Context, repo GraphRepo, p api.ExportGraphParams, start func(filename string) io.Writer) (truncated bool, err error)
	// IssuesTouching, IssueCode and BlockedNear read the planning file
	// (planning.md §6): issues_touching, code_of and blocked_near.
	IssuesTouching(ctx context.Context, repo GraphRepo, key string, p api.ListGraphIssuesTouchingParams) (api.GraphIssuesTouching, error)
	IssueCode(ctx context.Context, repo GraphRepo, number int64, p api.GetGraphIssueCodeParams) (api.GraphIssueCode, error)
	BlockedNear(ctx context.Context, repo GraphRepo, p api.ListGraphBlockedNearParams) (api.GraphBlockedNear, error)
	// NodeFiles is the file each of keys lives in, in ref's graph (keys it
	// doesn't have are left out): for leaving out of an agent's answers
	// what names a node of a file hidden from it only by key.
	NodeFiles(ctx context.Context, repo GraphRepo, ref string, keys []string) (map[string]string, error)
}

// GraphReadsUnimplemented answers every read with ErrNoGraph, for a Graph
// that serves only some (FakeGraph).
type GraphReadsUnimplemented struct{}

func (GraphReadsUnimplemented) Branches(context.Context, GraphRepo) (api.GraphBranchList, error) {
	return api.GraphBranchList{Branches: []api.GraphBranch{}}, nil
}

func (GraphReadsUnimplemented) NodeFiles(context.Context, GraphRepo, string, []string) (map[string]string, error) {
	return nil, ErrNoGraph
}

func (GraphReadsUnimplemented) Find(context.Context, GraphRepo, api.FindGraphNodesParams) (api.GraphNodeList, error) {
	return api.GraphNodeList{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Neighbors(context.Context, GraphRepo, string, api.ListGraphNeighborsParams) (api.GraphNeighborList, error) {
	return api.GraphNeighborList{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Traverse(context.Context, GraphRepo, string, api.TraverseGraphParams) (api.GraphSubgraph, error) {
	return api.GraphSubgraph{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Path(context.Context, GraphRepo, api.FindGraphPathParams) (api.GraphPath, error) {
	return api.GraphPath{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Dependents(context.Context, GraphRepo, string, api.ListGraphDependentsParams) (api.GraphDependents, error) {
	return api.GraphDependents{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Hubs(context.Context, GraphRepo, api.ListGraphHubsParams) (api.GraphNodeList, error) {
	return api.GraphNodeList{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Communities(context.Context, GraphRepo, api.ListGraphCommunitiesParams) (api.GraphCommunityList, error) {
	return api.GraphCommunityList{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Community(context.Context, GraphRepo, int, api.GetGraphCommunityParams) (api.GraphCommunityDetail, error) {
	return api.GraphCommunityDetail{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Cycles(context.Context, GraphRepo, api.ListGraphCyclesParams) (api.GraphCycleList, error) {
	return api.GraphCycleList{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Query(context.Context, GraphRepo, api.QueryGraphParams) (api.GraphQueryResult, error) {
	return api.GraphQueryResult{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Source(context.Context, GraphRepo, string, api.GetGraphSourceParams) (api.GraphSource, error) {
	return api.GraphSource{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Lookup(context.Context, GraphRepo, api.LookupGraphParams) (api.GraphLookup, error) {
	return api.GraphLookup{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Rules(context.Context, GraphRepo, api.CheckGraphRulesParams) (api.GraphRules, error) {
	return api.GraphRules{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Compare(context.Context, GraphRepo, api.CompareGraphBranchesParams) (api.GraphCompare, error) {
	return api.GraphCompare{}, ErrNoGraph
}

func (GraphReadsUnimplemented) BranchImpact(context.Context, GraphRepo, api.GetGraphImpactParams) (api.GraphImpact, error) {
	return api.GraphImpact{}, ErrNoGraph
}

func (GraphReadsUnimplemented) UpgradeImpact(context.Context, GraphRepo, api.GetGraphUpgradeImpactParams) (api.GraphUpgradeImpact, error) {
	return api.GraphUpgradeImpact{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Export(context.Context, GraphRepo, api.ExportGraphParams, func(string) io.Writer) (bool, error) {
	return false, ErrNoGraph
}

func (GraphReadsUnimplemented) IssuesTouching(context.Context, GraphRepo, string, api.ListGraphIssuesTouchingParams) (api.GraphIssuesTouching, error) {
	return api.GraphIssuesTouching{}, ErrNoGraph
}

func (GraphReadsUnimplemented) IssueCode(context.Context, GraphRepo, int64, api.GetGraphIssueCodeParams) (api.GraphIssueCode, error) {
	return api.GraphIssueCode{}, ErrNoGraph
}

func (GraphReadsUnimplemented) BlockedNear(context.Context, GraphRepo, api.ListGraphBlockedNearParams) (api.GraphBlockedNear, error) {
	return api.GraphBlockedNear{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Layout(context.Context, GraphRepo, api.GetGraphLayoutParams) (api.GraphLayout, error) {
	return api.GraphLayout{}, ErrNoGraph
}

func (GraphReadsUnimplemented) CommunityLinks(context.Context, GraphRepo, api.GetGraphCommunityLinksParams) (api.GraphCommunityLinks, error) {
	return api.GraphCommunityLinks{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Advisories(context.Context, GraphRepo, api.ListGraphAdvisoriesParams) (api.GraphAdvisories, error) {
	return api.GraphAdvisories{}, ErrNoGraph
}

func (GraphReadsUnimplemented) SBOM(context.Context, GraphRepo, string) (sbom.Doc, error) {
	return sbom.Doc{}, ErrNoGraph
}

// graphRead is a graph read's common part: it resolves ref to a branch,
// in place, reads, and digests the body for its ETag (same: ifNoneMatch
// holds it).
func graphRead[B any](s *Server, ctx context.Context, ref *string, op, ifNoneMatch string,
	read func(repo GraphRepo) (B, error)) (body B, etag string, same bool, err error) {
	r := s.repoFrom(ctx)
	branch, err := graphBranch(r, *ref)
	if err != nil {
		return body, "", false, err
	}
	*ref = branch
	if s.graph == nil {
		return body, "", false, noGraph(branch)
	}
	hid, err := s.hidden(ctx)
	if err != nil {
		return body, "", false, err
	}
	if err := graphHidden(hid, op, &body, nil); err != nil { // refusals before the read
		return body, "", false, err
	}
	if body, err = read(graphRepo(ctx, r)); err != nil {
		return body, "", false, graphError(err, branch)
	}
	if err := graphHidden(hid, op, &body, s.graphFiles(ctx, graphRepo(ctx, r), branch)); err != nil {
		return body, "", false, err
	}
	etag, same, err = graphETag(op, body, ifNoneMatch)
	return body, etag, same, err
}

// ListGraphBranches lists the repo's branches with a graph.
func (s *Server) ListGraphBranches(ctx context.Context, req api.ListGraphBranchesRequestObject) (api.ListGraphBranchesResponseObject, error) {
	r := s.repoFrom(ctx)
	body := api.GraphBranchList{Branches: []api.GraphBranch{}}
	if s.graph != nil {
		var err error
		if body, err = s.graph.Branches(ctx, graphRepo(ctx, r)); err != nil {
			return nil, err
		}
	}
	builds, err := s.graphBuilds(ctx, uuid.MustParse(r.ID))
	if err != nil {
		return nil, err
	}
	body.Builds = builds
	etag, same, err := graphETag("graph-branches", body, req.Params.IfNoneMatch)
	if err != nil || same {
		return api.ListGraphBranches304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.ListGraphBranches200JSONResponse{Body: body, Headers: api.ListGraphBranches200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// FindGraphNodes is the findGraphNodes operation.
func (s *Server) FindGraphNodes(ctx context.Context, req api.FindGraphNodesRequestObject) (api.FindGraphNodesResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-nodes", p.IfNoneMatch, func(repo GraphRepo) (api.GraphNodeList, error) {
		return s.graph.Find(ctx, repo, p)
	})
	if err != nil || same {
		return api.FindGraphNodes304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.FindGraphNodes200JSONResponse{Body: body, Headers: api.FindGraphNodes200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// ListGraphNeighbors is the listGraphNeighbors operation.
func (s *Server) ListGraphNeighbors(ctx context.Context, req api.ListGraphNeighborsRequestObject) (api.ListGraphNeighborsResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-neighbors", p.IfNoneMatch, func(repo GraphRepo) (api.GraphNeighborList, error) {
		return s.graph.Neighbors(ctx, repo, req.Key, p)
	})
	if err != nil || same {
		return api.ListGraphNeighbors304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.ListGraphNeighbors200JSONResponse{Body: body, Headers: api.ListGraphNeighbors200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// TraverseGraph is the traverseGraph operation.
func (s *Server) TraverseGraph(ctx context.Context, req api.TraverseGraphRequestObject) (api.TraverseGraphResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-traverse", p.IfNoneMatch, func(repo GraphRepo) (api.GraphSubgraph, error) {
		return s.graph.Traverse(ctx, repo, req.Key, p)
	})
	if err != nil || same {
		return api.TraverseGraph304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.TraverseGraph200JSONResponse{Body: body, Headers: api.TraverseGraph200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// FindGraphPath is the findGraphPath operation.
func (s *Server) FindGraphPath(ctx context.Context, req api.FindGraphPathRequestObject) (api.FindGraphPathResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-path", p.IfNoneMatch, func(repo GraphRepo) (api.GraphPath, error) {
		return s.graph.Path(ctx, repo, p)
	})
	if err != nil || same {
		return api.FindGraphPath304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.FindGraphPath200JSONResponse{Body: body, Headers: api.FindGraphPath200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// ListGraphDependents is the listGraphDependents operation.
func (s *Server) ListGraphDependents(ctx context.Context, req api.ListGraphDependentsRequestObject) (api.ListGraphDependentsResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-dependents", p.IfNoneMatch, func(repo GraphRepo) (api.GraphDependents, error) {
		return s.graph.Dependents(ctx, repo, req.Key, p)
	})
	if err != nil || same {
		return api.ListGraphDependents304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.ListGraphDependents200JSONResponse{Body: body, Headers: api.ListGraphDependents200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// ListGraphHubs is the listGraphHubs operation.
func (s *Server) ListGraphHubs(ctx context.Context, req api.ListGraphHubsRequestObject) (api.ListGraphHubsResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-hubs", p.IfNoneMatch, func(repo GraphRepo) (api.GraphNodeList, error) {
		return s.graph.Hubs(ctx, repo, p)
	})
	if err != nil || same {
		return api.ListGraphHubs304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.ListGraphHubs200JSONResponse{Body: body, Headers: api.ListGraphHubs200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// ListGraphCommunities is the listGraphCommunities operation.
func (s *Server) ListGraphCommunities(ctx context.Context, req api.ListGraphCommunitiesRequestObject) (api.ListGraphCommunitiesResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-communities", p.IfNoneMatch, func(repo GraphRepo) (api.GraphCommunityList, error) {
		return s.graph.Communities(ctx, repo, p)
	})
	if err != nil || same {
		return api.ListGraphCommunities304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.ListGraphCommunities200JSONResponse{Body: body, Headers: api.ListGraphCommunities200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// GetGraphCommunity is the getGraphCommunity operation.
func (s *Server) GetGraphCommunity(ctx context.Context, req api.GetGraphCommunityRequestObject) (api.GetGraphCommunityResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-community", p.IfNoneMatch, func(repo GraphRepo) (api.GraphCommunityDetail, error) {
		return s.graph.Community(ctx, repo, req.Id, p)
	})
	if err != nil || same {
		return api.GetGraphCommunity304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.GetGraphCommunity200JSONResponse{Body: body, Headers: api.GetGraphCommunity200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// ListGraphCycles is the listGraphCycles operation.
func (s *Server) ListGraphCycles(ctx context.Context, req api.ListGraphCyclesRequestObject) (api.ListGraphCyclesResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-cycles", p.IfNoneMatch, func(repo GraphRepo) (api.GraphCycleList, error) {
		return s.graph.Cycles(ctx, repo, p)
	})
	if err != nil || same {
		return api.ListGraphCycles304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.ListGraphCycles200JSONResponse{Body: body, Headers: api.ListGraphCycles200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// QueryGraph is the queryGraph operation.
func (s *Server) QueryGraph(ctx context.Context, req api.QueryGraphRequestObject) (api.QueryGraphResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-query", p.IfNoneMatch, func(repo GraphRepo) (api.GraphQueryResult, error) {
		return s.graph.Query(ctx, repo, p)
	})
	if err != nil || same {
		return api.QueryGraph304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.QueryGraph200JSONResponse{Body: body, Headers: api.QueryGraph200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// GetGraphSource is the getGraphSource operation.
func (s *Server) GetGraphSource(ctx context.Context, req api.GetGraphSourceRequestObject) (api.GetGraphSourceResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-source", p.IfNoneMatch, func(repo GraphRepo) (api.GraphSource, error) {
		return s.graph.Source(ctx, repo, req.Key, p)
	})
	if err != nil || same {
		return api.GetGraphSource304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.GetGraphSource200JSONResponse{Body: body, Headers: api.GetGraphSource200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// LookupGraph is the lookupGraph operation.
func (s *Server) LookupGraph(ctx context.Context, req api.LookupGraphRequestObject) (api.LookupGraphResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-lookup", p.IfNoneMatch, func(repo GraphRepo) (api.GraphLookup, error) {
		return s.graph.Lookup(ctx, repo, p)
	})
	if err != nil || same {
		return api.LookupGraph304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.LookupGraph200JSONResponse{Body: body, Headers: api.LookupGraph200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// CheckGraphRules is the checkGraphRules operation.
func (s *Server) CheckGraphRules(ctx context.Context, req api.CheckGraphRulesRequestObject) (api.CheckGraphRulesResponseObject, error) {
	p := req.Params
	if p.Baseline != "" && !validBranch(p.Baseline) {
		return nil, invalid("baseline", "not a branch name")
	}
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-rules", p.IfNoneMatch, func(repo GraphRepo) (api.GraphRules, error) {
		return s.graph.Rules(ctx, repo, p)
	})
	if err != nil || same {
		return api.CheckGraphRules304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.CheckGraphRules200JSONResponse{Body: body, Headers: api.CheckGraphRules200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// CompareGraphBranches is the compareGraphBranches operation.
func (s *Server) CompareGraphBranches(ctx context.Context, req api.CompareGraphBranchesRequestObject) (api.CompareGraphBranchesResponseObject, error) {
	p := req.Params
	if !validBranch(p.Head) {
		return nil, invalid("head", "not a branch name")
	}
	body, etag, same, err := graphRead(s, ctx, &p.Base, "graph-compare", p.IfNoneMatch, func(repo GraphRepo) (api.GraphCompare, error) {
		return s.graph.Compare(ctx, repo, p)
	})
	if err != nil || same {
		return api.CompareGraphBranches304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.CompareGraphBranches200JSONResponse{Body: body, Headers: api.CompareGraphBranches200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// GetGraphImpact is the getGraphImpact operation.
func (s *Server) GetGraphImpact(ctx context.Context, req api.GetGraphImpactRequestObject) (api.GetGraphImpactResponseObject, error) {
	p := req.Params
	if p.Head != "" && !validBranch(p.Head) {
		return nil, invalid("head", "not a branch name")
	}
	body, etag, same, err := graphRead(s, ctx, &p.Base, "graph-impact", p.IfNoneMatch, func(repo GraphRepo) (api.GraphImpact, error) {
		return s.graph.BranchImpact(ctx, repo, p)
	})
	if err != nil || same {
		return api.GetGraphImpact304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.GetGraphImpact200JSONResponse{Body: body, Headers: api.GetGraphImpact200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// GetGraphUpgradeImpact is the getGraphUpgradeImpact operation.
func (s *Server) GetGraphUpgradeImpact(ctx context.Context, req api.GetGraphUpgradeImpactRequestObject) (api.GetGraphUpgradeImpactResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-upgrade-impact", p.IfNoneMatch, func(repo GraphRepo) (api.GraphUpgradeImpact, error) {
		b, err := s.graph.UpgradeImpact(ctx, repo, p)
		if err == nil && b.Pending {
			// Pending is a version asked of the reference worker.
			requested(ctx, []string{b.Dependency + "@" + b.To})
		}
		return b, err
	})
	if err != nil || same {
		return api.GetGraphUpgradeImpact304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.GetGraphUpgradeImpact200JSONResponse{Body: body, Headers: api.GetGraphUpgradeImpact200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// ListGraphAdvisories is the listGraphAdvisories operation.
func (s *Server) ListGraphAdvisories(ctx context.Context, req api.ListGraphAdvisoriesRequestObject) (api.ListGraphAdvisoriesResponseObject, error) {
	p := req.Params
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-advisories", p.IfNoneMatch, func(repo GraphRepo) (api.GraphAdvisories, error) {
		b, err := s.graph.Advisories(ctx, repo, p)
		if asked := pendingAsked(b); err == nil && len(asked) > 0 {
			requested(ctx, asked)
		}
		if err != nil || hid == nil {
			return b, err
		}
		// An agent's: the SBOM's rule (hideSBOM) says which dependencies.
		d, err := s.graph.SBOM(ctx, repo, p.Ref)
		if err != nil {
			return b, err
		}
		kept := hideSBOM(hid, &d)
		b.Matches = slices.DeleteFunc(slices.Clone(b.Matches), func(m api.GraphAdvisoryMatch) bool { return !kept[m.Dependency] })
		return b, nil
	})
	if err != nil || same {
		return api.ListGraphAdvisories304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.ListGraphAdvisories200JSONResponse{Body: body, Headers: api.ListGraphAdvisories200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// requested marks a read that asked the reference worker for dependency
// versions (or packages of them) Hagane lacks, so its x-audit event,
// graph.dependency.requested, is recorded: the names leave for a public
// registry. The request itself records no one.
func requested(ctx context.Context, versions []string) {
	st := stateFrom(ctx)
	st.wrote = true
	st.detail = map[string]any{"dependencies": versions}
}

// GetGraphLayout is the getGraphLayout operation.
func (s *Server) GetGraphLayout(ctx context.Context, req api.GetGraphLayoutRequestObject) (api.GetGraphLayoutResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-layout", p.IfNoneMatch, func(repo GraphRepo) (api.GraphLayout, error) {
		return s.graph.Layout(ctx, repo, p)
	})
	if err != nil || same {
		return api.GetGraphLayout304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.GetGraphLayout200JSONResponse{Body: body, Headers: api.GetGraphLayout200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// GetGraphCommunityLinks is the getGraphCommunityLinks operation.
func (s *Server) GetGraphCommunityLinks(ctx context.Context, req api.GetGraphCommunityLinksRequestObject) (api.GetGraphCommunityLinksResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-community-links", p.IfNoneMatch, func(repo GraphRepo) (api.GraphCommunityLinks, error) {
		return s.graph.CommunityLinks(ctx, repo, p)
	})
	if err != nil || same {
		return api.GetGraphCommunityLinks304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.GetGraphCommunityLinks200JSONResponse{Body: body, Headers: api.GetGraphCommunityLinks200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// ExportGraph is the exportGraph operation: the file is written when the
// response is, so a graph that isn't there still answers with a problem.
func (s *Server) ExportGraph(ctx context.Context, req api.ExportGraphRequestObject) (api.ExportGraphResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	branch, err := graphBranch(r, p.Ref)
	if err != nil {
		return nil, err
	}
	p.Ref = branch
	if hid, err := s.hidden(ctx); err != nil {
		return nil, err
	} else if err := graphHidden(hid, "graph-export", &p, nil); err != nil {
		return nil, err
	}
	if s.graph == nil {
		return nil, noGraph(branch)
	}
	return graphExport{s: s, ctx: ctx, repo: graphRepo(ctx, r), p: p}, nil
}

type graphExport struct {
	s    *Server
	ctx  context.Context
	repo GraphRepo
	p    api.ExportGraphParams
}

// truncatedTrailer says the export stopped at its node limit.
const truncatedTrailer = "X-Hagane-Truncated"

func (e graphExport) VisitExportGraphResponse(w http.ResponseWriter) error {
	started := false
	truncated, err := e.s.graph.Export(e.ctx, e.repo, e.p, func(filename string) io.Writer {
		h := w.Header()
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
		// As a raw file is: the export holds the repo's names, and an
		// SVG must never render on the forge's origin.
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Trailer", truncatedTrailer)
		w.WriteHeader(http.StatusOK)
		started = true
		return w
	})
	if started {
		if err != nil {
			// The status line is out: the body just ends early.
			slog.Warn("graph export ended early", "repo", e.repo.ID, "ref", e.p.Ref, "err", err)
			return nil
		}
		w.Header().Set(truncatedTrailer, strconv.FormatBool(truncated))
		return nil
	}
	return graphError(err, e.p.Ref)
}
