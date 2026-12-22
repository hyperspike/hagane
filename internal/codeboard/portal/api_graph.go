package portal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/oapi-codegen/runtime"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph/export"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
)

// The code graph endpoints are thin adapters over codegraph.Service, which
// runs every read in the caller's read-only transaction under row-level
// security, exactly as the MCP graph tools do.

func (s *apiServer) graphs() (*codegraph.Service, error) {
	if s.p.o.Graphs == nil {
		return nil, apiErr(http.StatusNotFound, apigen.ErrorErrorNotFound, "This server has no code graph.")
	}
	return s.p.o.Graphs, nil
}

func gref(scope, repo, ref string) codegraph.GraphRef {
	return codegraph.GraphRef{Scope: scope, Repo: repo, Ref: ref}
}

func (s *apiServer) ListGraphs(ctx context.Context, _ apigen.ListGraphsRequestObject) (apigen.ListGraphsResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	pr := principal(ctx)
	scopes, err := s.p.o.Memory.BrowsableScopes(ctx, pr)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(scopes, func(a, b memory.Scope) int { return strings.Compare(a.Path, b.Path) })
	out := apigen.ListGraphs200JSONResponse{Scopes: []apigen.ScopeGraphs{}}
	for _, sc := range scopes {
		list, err := gs.ListGraphs(ctx, pr, sc.ID.String())
		if err != nil {
			if errors.Is(err, memory.ErrNotFound) {
				continue
			}
			return nil, err
		}
		if len(list) > 0 {
			// A hint for the page; DropGraphs and SetFetchDependencies check
			// the role themselves.
			role, _, err := s.p.o.Memory.EffectiveRoleOn(ctx, pr, sc.ID.String())
			if err != nil && !errors.Is(err, memory.ErrNotFound) {
				return nil, err
			}
			out.Scopes = append(out.Scopes, apigen.ScopeGraphs{Scope: scopeOut(sc), Graphs: list,
				CanDrop: role.AtLeast(memory.RoleMaintainer)})
		}
	}
	return out, nil
}

func (s *apiServer) DropGraphs(ctx context.Context, rq apigen.DropGraphsRequestObject) (apigen.DropGraphsResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	if rq.Body == nil {
		return nil, apiErr(http.StatusBadRequest, apigen.ErrorErrorInvalid, "A request body is required.")
	}
	res, err := gs.DropGraphs(ctx, principal(ctx), rq.Body.Scope, rq.Body.Repo, rq.Body.Ref)
	if err != nil {
		return nil, err
	}
	return apigen.DropGraphs200JSONResponse(res), nil
}

func (s *apiServer) SetFetchDependencies(ctx context.Context, rq apigen.SetFetchDependenciesRequestObject) (apigen.SetFetchDependenciesResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	if rq.Body == nil {
		return nil, apiErr(http.StatusBadRequest, apigen.ErrorErrorInvalid, "A request body is required.")
	}
	res, err := gs.SetFetchDependencies(ctx, principal(ctx), rq.Body.Scope, rq.Body.Repo, rq.Body.FetchDependencies)
	if err != nil {
		return nil, err
	}
	return apigen.SetFetchDependencies200JSONResponse(res), nil
}

func (s *apiServer) GetGraphReport(ctx context.Context, rq apigen.GetGraphReportRequestObject) (apigen.GetGraphReportResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, r, err := gs.GraphReport(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref))
	if err != nil {
		return nil, err
	}
	out := jsonReport{cache: reportCache(r.Tag(), "json", q.IfNoneMatch)}
	out.resp.Body.Graph, out.resp.Body.Report = g, r
	return out, nil
}

// reportCaching is how a graph report may be cached. The graph worker's
// stored report has a tag (codegraph.Report.Tag): it is sent with an ETag
// and Cache-Control "private, no-cache", so a browser keeps it and
// revalidates it on each use, and an If-None-Match naming it gets 304. The
// response is only reached once the caller's access to the graph has been
// checked, so a 304 says nothing a 200 would not. A report built per
// request has no tag and keeps the portal's default no-store.
type reportCaching struct {
	etag        string
	notModified bool
}

// reportCache returns the caching of a report with tag in variant, one of
// its representations.
func reportCache(tag, variant, ifNoneMatch string) reportCaching {
	if tag == "" {
		return reportCaching{}
	}
	c := reportCaching{etag: `W/"` + tag + "." + variant + `"`}
	c.notModified = etagMatch(ifNoneMatch, c.etag)
	return c
}

// etagMatch is If-None-Match's weak comparison (RFC 9110, 13.1.2).
func etagMatch(header, etag string) bool {
	want := strings.TrimPrefix(etag, "W/")
	for t := range strings.SplitSeq(header, ",") {
		t = strings.TrimSpace(t)
		if t == "*" || strings.TrimPrefix(t, "W/") == want {
			return true
		}
	}
	return false
}

// write sets the caching headers and reports whether the response is 304,
// which it has then written.
func (c reportCaching) write(w http.ResponseWriter) (done bool) {
	if c.etag == "" {
		return false
	}
	w.Header().Set("ETag", c.etag)
	w.Header().Set("Cache-Control", "private, no-cache")
	if c.notModified {
		w.WriteHeader(http.StatusNotModified)
	}
	return c.notModified
}

// jsonReport is the report as JSON, with its caching headers.
type jsonReport struct {
	resp  apigen.GetGraphReport200JSONResponse // its Body; the headers are cache's
	cache reportCaching
}

func (j jsonReport) VisitGetGraphReportResponse(w http.ResponseWriter) error {
	var buf bytes.Buffer
	if err := runtime.JSONMarshalWrite(&buf, j.resp.Body); err != nil {
		return err
	}
	if j.cache.write(w) {
		return nil
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, err := buf.WriteTo(w)
	return err
}

// markdownReport is GRAPH_REPORT.md as an attachment.
type markdownReport struct {
	body, filename string
	cache          reportCaching
}

func (m markdownReport) VisitGetGraphReportMarkdownResponse(w http.ResponseWriter) error {
	if m.cache.write(w) {
		return nil
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": m.filename}))
	w.WriteHeader(http.StatusOK)
	_, err := io.WriteString(w, m.body)
	return err
}

func (s *apiServer) GetGraphReportMarkdown(ctx context.Context, rq apigen.GetGraphReportMarkdownRequestObject) (apigen.GetGraphReportMarkdownResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, r, err := gs.GraphReport(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref))
	if err != nil {
		return nil, err
	}
	return markdownReport{body: r.Markdown(g), filename: "GRAPH_REPORT.md", cache: reportCache(r.Tag(), "md", q.IfNoneMatch)}, nil
}

// GetGraphAdvisories returns the vulnerability advisories affecting the
// graph's dependencies (docs/decisions/dependency-advisories.md).
func (s *apiServer) GetGraphAdvisories(ctx context.Context, rq apigen.GetGraphAdvisoriesRequestObject) (apigen.GetGraphAdvisoriesResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, rep, err := gs.Advisories(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), codegraph.AdvisoryInput{Advisory: q.Advisory,
		Dependency: q.Dependency, MinLevel: string(q.MinLevel), Limit: q.Limit})
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphAdvisories200JSONResponse{Graph: g, Advisories: rep}, nil
}

// GetDecisionGraph returns the repository's decision records and the
// links between them.
func (s *apiServer) GetDecisionGraph(ctx context.Context, rq apigen.GetDecisionGraphRequestObject) (apigen.GetDecisionGraphResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, dg, err := gs.DecisionGraph(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref))
	if err != nil {
		return nil, err
	}
	return apigen.GetDecisionGraph200JSONResponse{Graph: g, Decisions: dg}, nil
}

func (s *apiServer) GetGraphStats(ctx context.Context, rq apigen.GetGraphStatsRequestObject) (apigen.GetGraphStatsResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, st, err := gs.GraphStats(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref))
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphStats200JSONResponse{Graph: g, Stats: st}, nil
}

func (s *apiServer) GetGraphHubs(ctx context.Context, rq apigen.GetGraphHubsRequestObject) (apigen.GetGraphHubsResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, ns, err := gs.Hubs(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), q.Limit, q.IncludeFiles, false, q.ByDegree)
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphHubs200JSONResponse{Graph: g, Nodes: nonNil(ns)}, nil
}

func (s *apiServer) ListGraphCommunities(ctx context.Context, rq apigen.ListGraphCommunitiesRequestObject) (apigen.ListGraphCommunitiesResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, cs, err := gs.Communities(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), q.Limit)
	if err != nil {
		return nil, err
	}
	return apigen.ListGraphCommunities200JSONResponse{Graph: g, Communities: nonNil(cs)}, nil
}

func (s *apiServer) GetCommunityOverview(ctx context.Context, rq apigen.GetCommunityOverviewRequestObject) (apigen.GetCommunityOverviewResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, ov, err := gs.CommunityOverview(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), q.Limit)
	if err != nil {
		return nil, err
	}
	return apigen.GetCommunityOverview200JSONResponse{Graph: g, Overview: ov}, nil
}

func (s *apiServer) GetGraphLayout(ctx context.Context, rq apigen.GetGraphLayoutRequestObject) (apigen.GetGraphLayoutResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, l, err := gs.Layout(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), q.Limit)
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphLayout200JSONResponse{Graph: g, Layout: l}, nil
}

func (s *apiServer) GetGraphCommunity(ctx context.Context, rq apigen.GetGraphCommunityRequestObject) (apigen.GetGraphCommunityResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, d, err := gs.Community(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), q.Id, q.Node, q.Limit)
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphCommunity200JSONResponse{Graph: g, Community: d}, nil
}

func (s *apiServer) FindGraphNodes(ctx context.Context, rq apigen.FindGraphNodesRequestObject) (apigen.FindGraphNodesResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q, pr := rq.Params, principal(ctx)
	ref := gref(q.Scope, q.Repo, q.Ref)
	if q.Semantic {
		g, ns, meta, err := gs.SearchNodesOpts(ctx, pr, ref, codegraph.SearchOptions{Query: q.Q, Kinds: q.Kinds, Limit: q.Limit, Names: q.Names})
		if err != nil {
			return nil, err
		}
		return apigen.FindGraphNodes200JSONResponse{Graph: g, Nodes: nonNil(ns), Semantic: meta}, nil
	}
	g, ns, err := gs.FindNodes(ctx, pr, ref, q.Q, q.Kinds, q.PathPrefix, q.Limit)
	if err != nil {
		return nil, err
	}
	return apigen.FindGraphNodes200JSONResponse{Graph: g, Nodes: nonNil(ns)}, nil
}

func (s *apiServer) GetGraphNode(ctx context.Context, rq apigen.GetGraphNodeRequestObject) (apigen.GetGraphNodeResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, d, err := gs.Node(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), q.Node, q.Limit)
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphNode200JSONResponse{Graph: g, Node: d}, nil
}

func (s *apiServer) GetGraphSubgraph(ctx context.Context, rq apigen.GetGraphSubgraphRequestObject) (apigen.GetGraphSubgraphResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, sg, err := gs.Traverse(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), q.Node, q.Depth, string(q.Direction), q.Kinds, q.Limit)
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphSubgraph200JSONResponse{Graph: g, Subgraph: sg}, nil
}

func (s *apiServer) GetGraphPath(ctx context.Context, rq apigen.GetGraphPathRequestObject) (apigen.GetGraphPathResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, path, err := gs.ShortestPath(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), q.From, q.To, q.MaxDepth, nil, q.Directed)
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphPath200JSONResponse{Graph: g, Path: path}, nil
}

func (s *apiServer) GetGraphAffected(ctx context.Context, rq apigen.GetGraphAffectedRequestObject) (apigen.GetGraphAffectedResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, im, err := gs.Affected(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), q.Node, q.Depth, q.Limit)
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphAffected200JSONResponse{Graph: g, Impact: im}, nil
}

func (s *apiServer) GetGraphCycles(ctx context.Context, rq apigen.GetGraphCyclesRequestObject) (apigen.GetGraphCyclesResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, cs, total, err := gs.Cycles(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), q.Limit)
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphCycles200JSONResponse{Graph: g, Cycles: nonNil(cs), Total: total}, nil
}

func (s *apiServer) GetGraphSource(ctx context.Context, rq apigen.GetGraphSourceRequestObject) (apigen.GetGraphSourceResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, src, err := gs.Source(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), codegraph.SourceInput{Node: q.Node, Section: q.Section, Context: q.Context})
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphSource200JSONResponse{Graph: g, Source: src}, nil
}

func (s *apiServer) GrepGraphSource(ctx context.Context, rq apigen.GrepGraphSourceRequestObject) (apigen.GrepGraphSourceResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	g, res, err := gs.Grep(ctx, principal(ctx), gref(q.Scope, q.Repo, q.Ref), codegraph.GrepInput{
		Pattern: q.Pattern, Regex: q.Regex, CaseSensitive: q.CaseSensitive, PathPrefix: q.PathPrefix, Limit: q.Limit})
	if err != nil {
		return nil, err
	}
	return apigen.GrepGraphSource200JSONResponse{Graph: g, Result: res}, nil
}

func (s *apiServer) GetGraphDiff(ctx context.Context, rq apigen.GetGraphDiffRequestObject) (apigen.GetGraphDiffResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q, pr := rq.Params, principal(ctx)
	var d codegraph.GraphDiff
	if q.Since != "" {
		d, err = gs.History(ctx, pr, gref(q.Scope, q.Repo, q.Head), q.Since, q.Limit)
	} else {
		d, err = gs.Diff(ctx, pr, q.Scope, q.Repo, q.Base, q.Head, q.Limit)
	}
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphDiff200JSONResponse(d), nil
}

func (s *apiServer) GetGraphImpact(ctx context.Context, rq apigen.GetGraphImpactRequestObject) (apigen.GetGraphImpactResponseObject, error) {
	gs, err := s.graphs()
	if err != nil {
		return nil, err
	}
	q := rq.Params
	im, err := gs.Impact(ctx, principal(ctx), codegraph.ImpactInput{Scope: q.Scope, Repo: q.Repo, Base: q.Base, Head: q.Head, Depth: q.Depth})
	if err != nil {
		return nil, err
	}
	return apigen.GetGraphImpact200JSONResponse(im), nil
}

// --- export ----------------------------------------------------------------------

// graphExport streams an export when the response is written. Until the
// graph has been resolved nothing is written, so a missing or hidden graph
// still answers with the usual JSON error.
type graphExport struct {
	s      *apiServer
	ctx    context.Context
	ref    codegraph.GraphRef
	format export.Format
	opt    codegraph.ExportOptions
}

// startSink writes the response headers when the export begins.
type startSink struct {
	codegraph.ExportSink
	w         http.ResponseWriter
	format    export.Format
	started   bool
	truncated bool
}

func (k *startSink) Begin(g codegraph.Graph) error {
	h := k.w.Header()
	h.Set("Content-Type", k.format.ContentType())
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": k.format.Filename(g)}))
	h.Set("Trailer", "X-Codeboard-Truncated")
	k.w.WriteHeader(http.StatusOK)
	k.started = true
	return k.ExportSink.Begin(g)
}

// communityStartSink is a startSink whose format wants community
// summaries (codegraph.CommunitySink); Export only reads them for such a
// sink.
type communityStartSink struct {
	*startSink
	cs codegraph.CommunitySink
}

func (k communityStartSink) Communities(cs []codegraph.Community) error { return k.cs.Communities(cs) }

func (k *startSink) End(truncated bool) error {
	k.truncated = truncated
	if err := k.ExportSink.End(truncated); err != nil {
		return err
	}
	k.w.Header().Set("X-Codeboard-Truncated", fmt.Sprint(truncated))
	return nil
}

func (e graphExport) VisitExportGraphResponse(w http.ResponseWriter) error {
	gs, err := e.s.graphs()
	if err != nil {
		return err
	}
	inner := export.New(e.format, w)
	sink := &startSink{ExportSink: inner, w: w, format: e.format}
	var out codegraph.ExportSink = sink
	if cs, ok := inner.(codegraph.CommunitySink); ok {
		out = communityStartSink{startSink: sink, cs: cs}
	}
	_, err = gs.Export(e.ctx, principal(e.ctx), e.ref, e.opt, out)
	if err != nil && sink.started {
		// The status line is out; the body simply ends early.
		e.s.p.log.Warn("graph export ended early", "err", err, "request_id", memory.RequestID(e.ctx))
		return nil
	}
	return err
}

func (s *apiServer) ExportGraph(ctx context.Context, rq apigen.ExportGraphRequestObject) (apigen.ExportGraphResponseObject, error) {
	q := rq.Params
	f, err := export.ParseFormat(string(q.Format))
	if err != nil {
		return nil, &memory.ValidationError{Msg: err.Error()}
	}
	return graphExport{s: s, ctx: ctx, ref: gref(q.Scope, q.Repo, q.Ref), format: f,
		opt: codegraph.ExportOptions{Synthetic: q.Synthetic, MaxNodes: s.p.cfg.ExportMaxNodes}}, nil
}
