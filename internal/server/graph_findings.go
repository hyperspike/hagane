package server

import (
	"context"

	"github.com/hyperspike/hagane/internal/api"
)

// GraphFindings keeps CI's findings on a branch's graph
// (docs/design/s5-graph.md, open question 1). Findings are the repo's
// writers': the implementation grants the caller write on the repo, which
// the graph database's findings policies check, for both.
type GraphFindings interface {
	// Findings lists a branch's findings; p.Ref is resolved.
	Findings(ctx context.Context, repo GraphRepo, p api.ListGraphFindingsParams) (api.GraphFindingList, error)
	// UploadFindings replaces, per tool, a branch's findings with in's.
	UploadFindings(ctx context.Context, repo GraphRepo, in api.GraphFindingsUpload) (api.GraphFindingsUploadResult, error)
}

func (GraphReadsUnimplemented) Findings(context.Context, GraphRepo, api.ListGraphFindingsParams) (api.GraphFindingList, error) {
	return api.GraphFindingList{}, ErrNoGraph
}

func (GraphReadsUnimplemented) UploadFindings(context.Context, GraphRepo, api.GraphFindingsUpload) (api.GraphFindingsUploadResult, error) {
	return api.GraphFindingsUploadResult{}, ErrNoGraph
}

// ListGraphFindings is the listGraphFindings operation.
func (s *Server) ListGraphFindings(ctx context.Context, req api.ListGraphFindingsRequestObject) (api.ListGraphFindingsResponseObject, error) {
	p := req.Params
	if p.Baseline != "" && !validBranch(p.Baseline) {
		return nil, invalid("baseline", "not a branch name")
	}
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-findings", p.IfNoneMatch, func(repo GraphRepo) (api.GraphFindingList, error) {
		return s.graph.Findings(ctx, repo, p)
	})
	if err != nil || same {
		return api.ListGraphFindings304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.ListGraphFindings200JSONResponse{Body: body, Headers: api.ListGraphFindings200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// UploadGraphFindings is the uploadGraphFindings operation.
func (s *Server) UploadGraphFindings(ctx context.Context, req api.UploadGraphFindingsRequestObject) (api.UploadGraphFindingsResponseObject, error) {
	b := *req.Body
	if !validBranch(b.Ref) {
		return nil, invalid("ref", "not a branch name")
	}
	if s.graph == nil {
		return nil, noGraph(b.Ref)
	}
	out, err := s.graph.UploadFindings(ctx, graphRepo(ctx, s.repoFrom(ctx)), b)
	if err != nil {
		return nil, graphError(err, b.Ref)
	}
	st := stateFrom(ctx)
	tools := map[string]any{}
	for _, t := range out.Tools {
		tools[t.Tool] = map[string]any{"stored": t.Stored, "introduced": t.Introduced, "fixed": t.Fixed}
	}
	st.detail = map[string]any{"ref": b.Ref, "commit_id": b.CommitId, "tools": tools}
	if r := s.repoFrom(ctx); b.Ref == r.DefaultBranch {
		s.vulnDirty(ctx, r.ID)
	}
	return api.UploadGraphFindings200JSONResponse(out), nil
}
