package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/hyperspike/hagane/internal/api"
)

// GraphSearch searches a branch's code: by text (grep, from git at the
// graph's commit) and by meaning (embeddings of its symbols). It is its own
// interface so that forge-wide search can put these behind a shared one
// later; p.Ref is resolved, as for GraphReads.
type GraphSearch interface {
	Grep(ctx context.Context, repo GraphRepo, p api.SearchGraphCodeParams) (api.GraphGrepResult, error)
	Semantic(ctx context.Context, repo GraphRepo, p api.SearchGraphSemanticParams) (api.GraphSearchResult, error)
}

// GraphTextSearch is code search by text over many repos at once, from
// their branch graphs' indexed text (one query, not a Grep each). A Graph
// may implement it; code search falls back to Grep for repos without it.
type GraphTextSearch interface {
	// GrepRepos searches each target's branch. Its result has an entry
	// per target, in order: nil for a target whose text isn't indexed.
	// All the targets are read for one caller (their GraphRepo's).
	GrepRepos(ctx context.Context, targets []GraphTarget, q GraphGrepQuery) ([]*api.GraphGrepResult, error)
}

// GraphTarget is a repo's branch to search.
type GraphTarget struct {
	Repo   GraphRepo
	Branch string
}

// GraphGrepQuery is a text search: a literal or, with Regex, a regular
// expression; under PathPrefix; at most Limit lines in all.
type GraphGrepQuery struct {
	Pattern              string
	Regex, CaseSensitive bool
	PathPrefix           string
	Limit                int
}

// ErrSemanticUnavailable is semantic search on a Hagane with no embedding
// model (503).
var ErrSemanticUnavailable = errors.New("semantic code search is unavailable")

func (GraphReadsUnimplemented) Grep(context.Context, GraphRepo, api.SearchGraphCodeParams) (api.GraphGrepResult, error) {
	return api.GraphGrepResult{}, ErrNoGraph
}

func (GraphReadsUnimplemented) Semantic(context.Context, GraphRepo, api.SearchGraphSemanticParams) (api.GraphSearchResult, error) {
	return api.GraphSearchResult{}, ErrNoGraph
}

// SearchGraphCode is the searchGraphCode operation.
func (s *Server) SearchGraphCode(ctx context.Context, req api.SearchGraphCodeRequestObject) (api.SearchGraphCodeResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-grep", p.IfNoneMatch, func(repo GraphRepo) (api.GraphGrepResult, error) {
		return s.graph.Grep(ctx, repo, p)
	})
	if err != nil || same {
		return api.SearchGraphCode304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.SearchGraphCode200JSONResponse{Body: body, Headers: api.SearchGraphCode200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// SearchGraphSemantic is the searchGraphSemantic operation.
func (s *Server) SearchGraphSemantic(ctx context.Context, req api.SearchGraphSemanticRequestObject) (api.SearchGraphSemanticResponseObject, error) {
	p := req.Params
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-search", p.IfNoneMatch, func(repo GraphRepo) (api.GraphSearchResult, error) {
		return s.graph.Semantic(ctx, repo, p)
	})
	if errors.Is(err, ErrSemanticUnavailable) {
		return nil, problem(http.StatusServiceUnavailable, "semantic_unavailable",
			"This Hagane has no embedding model for semantic search. Use findGraphNodes to search by name, or searchGraphCode by text.")
	}
	if err != nil || same {
		return api.SearchGraphSemantic304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.SearchGraphSemantic200JSONResponse{Body: body, Headers: api.SearchGraphSemantic200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}
