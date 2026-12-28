package graphsvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph/export"
	"github.com/hyperspike/hagane/internal/server"
)

// The navigation reads (server.GraphReads). Each names the graph it read:
// ref and commit_id, which can trail the branch.

// read opens r's branch graph for one read: the caller with r alone
// granted, and the graph's name.
//
// dep, when set, names a dependency version's graph in the reference tier
// to read instead: every caller reads those (codegraph's dependencygraph.go).
func read(r server.GraphRepo, branch, dep string) (c callerRef, err error) {
	ac, repo, err := caller(r)
	if dep != "" {
		return callerRef{ac, codegraph.GraphRef{Dependency: dep}}, err
	}
	if branch != "" && branch == r.DefaultBranch {
		readPlanning(&ac, r, repo)
	}
	return callerRef{ac, codegraph.GraphRef{RepoID: repo, Ref: branch}}, err
}

// readPlanning grants c what it reads of the planning file
// (planning.md §6), on a read of the default branch's graph and no other:
// its issues with repo.issues.read, and of its projects those Hagane
// says. The graph database hides the rest (codeboard 00069). Every read
// of a branch's graph comes through read, so this is the one place a
// read is granted the planning; any other read has none of it.
func readPlanning(c *access.Caller, r server.GraphRepo, repo uuid.UUID) {
	if !r.Planning {
		return
	}
	c.Grants.PlanningRepos = []uuid.UUID{repo}
	for _, p := range r.Projects {
		if id, err := uuid.Parse(p); err == nil {
			c.Grants.ReadProjects = append(c.Grants.ReadProjects, id)
		}
	}
}

// Branches are the repo's branches with a graph.
func (s *Service) Branches(ctx context.Context, r server.GraphRepo) (api.GraphBranchList, error) {
	c, repo, err := caller(r)
	if err != nil {
		return api.GraphBranchList{}, err
	}
	gs, err := s.graph.ListGraphs(ctx, c, repo)
	if err != nil && !errors.Is(err, codegraph.ErrNoGraph) {
		return api.GraphBranchList{}, mapErr(err)
	}
	out := api.GraphBranchList{Branches: make([]api.GraphBranch, 0, len(gs))}
	for _, g := range gs {
		out.Branches = append(out.Branches, api.GraphBranch{Ref: g.Ref, CommitId: g.HeadCommit, UpdatedAt: g.UpdatedAt,
			AnalyticsPending: g.AnalyticsPending})
	}
	return out, nil
}

// Find finds nodes by name.
func (s *Service) Find(ctx context.Context, r server.GraphRepo, p api.FindGraphNodesParams) (api.GraphNodeList, error) {
	c, err := read(r, p.Ref, p.Dependency)
	if err != nil {
		return api.GraphNodeList{}, err
	}
	g, ns, err := s.graph.FindNodes(ctx, c.Caller, c.ref, p.Q, p.Kind, p.PathPrefix, p.Limit)
	if err != nil {
		return api.GraphNodeList{}, c.mapErr(err)
	}
	out := api.GraphNodeList{Ref: g.Ref, CommitId: g.HeadCommit, Nodes: nodes(ns)}
	for _, n := range ns {
		// Approximate matches, and only they, carry a similarity.
		out.Approximate = out.Approximate || n.Similarity != nil
	}
	if p.IncludeSource {
		if out.SourceNote, err = s.inlineSource(ctx, r, c, g, p.SourceChars, out.Nodes, false); err != nil {
			return api.GraphNodeList{}, err
		}
	}
	return out, nil
}

// Neighbors lists a node's direct neighbours.
func (s *Service) Neighbors(ctx context.Context, r server.GraphRepo, key string, p api.ListGraphNeighborsParams) (api.GraphNeighborList, error) {
	c, err := read(r, p.Ref, p.Dependency)
	if err != nil {
		return api.GraphNeighborList{}, err
	}
	g, n, nb, err := s.graph.Neighbors(ctx, c.Caller, c.ref, key, string(p.Direction), p.EdgeKind, p.Limit)
	if err != nil {
		return api.GraphNeighborList{}, c.mapErr(err)
	}
	out := api.GraphNeighborList{Ref: g.Ref, CommitId: g.HeadCommit, Node: node(n), Neighbors: make([]api.GraphNeighbor, 0, len(nb))}
	for _, x := range nb {
		out.Neighbors = append(out.Neighbors, neighbor(x))
	}
	return out, nil
}

// Traverse is the subgraph around a node.
func (s *Service) Traverse(ctx context.Context, r server.GraphRepo, key string, p api.TraverseGraphParams) (api.GraphSubgraph, error) {
	c, err := read(r, p.Ref, p.Dependency)
	if err != nil {
		return api.GraphSubgraph{}, err
	}
	g, sg, err := s.graph.Traverse(ctx, c.Caller, c.ref, key, p.Depth, string(p.Direction), p.EdgeKind, p.Limit)
	if err != nil {
		return api.GraphSubgraph{}, c.mapErr(err)
	}
	out := api.GraphSubgraph{Ref: g.Ref, CommitId: g.HeadCommit, Root: node(sg.Root), Nodes: nodes(sg.Nodes),
		Edges: make([]api.GraphEdge, 0, len(sg.Edges)), Capped: sg.Capped, Stale: sg.Stale}
	for _, e := range sg.Edges {
		out.Edges = append(out.Edges, api.GraphEdge{Src: e.Src, Dst: e.Dst, EdgeKind: e.Kind,
			Provenance: api.GraphEdgeProvenance(e.Provenance), File: e.File, Line: e.Line})
	}
	if p.Diagram == api.Mermaid {
		var b strings.Builder
		if err := export.FlowMermaid(&b, g, sg); err != nil {
			return api.GraphSubgraph{}, err
		}
		out.Mermaid = b.String()
	}
	return out, nil
}

// Path is the shortest chain of edges between two nodes.
func (s *Service) Path(ctx context.Context, r server.GraphRepo, p api.FindGraphPathParams) (api.GraphPath, error) {
	c, err := read(r, p.Ref, p.Dependency)
	if err != nil {
		return api.GraphPath{}, err
	}
	g, path, err := s.graph.ShortestPath(ctx, c.Caller, c.ref, p.From, p.To, p.MaxDepth, p.EdgeKind, p.Directed)
	if err != nil {
		return api.GraphPath{}, c.mapErr(err)
	}
	out := api.GraphPath{Ref: g.Ref, CommitId: g.HeadCommit, Found: path.Found, Direction: api.GraphPathDirection(path.Direction),
		Meet: path.Meet, Steps: make([]api.GraphPathStep, 0, len(path.Steps)), Stale: path.Stale, Limited: path.Limited}
	for _, st := range path.Steps {
		out.Steps = append(out.Steps, api.GraphPathStep{Node: node(st.Node), Via: st.Via, Reverse: st.Reverse})
	}
	return out, nil
}

// Dependents is what transitively depends on a node.
func (s *Service) Dependents(ctx context.Context, r server.GraphRepo, key string, p api.ListGraphDependentsParams) (api.GraphDependents, error) {
	c, err := read(r, p.Ref, p.Dependency)
	if err != nil {
		return api.GraphDependents{}, err
	}
	g, im, err := s.graph.Affected(ctx, c.Caller, c.ref, key, p.Depth, p.Limit)
	if err != nil {
		return api.GraphDependents{}, c.mapErr(err)
	}
	out := api.GraphDependents{Ref: g.Ref, CommitId: g.HeadCommit, Node: node(im.Node), Dependents: nodes(im.Dependents),
		Files: fileImpacts(im.Files), Tests: tests(im.Tests), TestRuns: testRuns(im.TestRuns),
		ChangesWith: partners(im.ChangesWith), Hotspots: make([]api.GraphHotspot, 0, len(im.Hotspots)),
		Capped: im.Capped, TestsCapped: im.TestsCapped, Stale: im.Stale}
	for _, h := range im.Hotspots {
		out.Hotspots = append(out.Hotspots, api.GraphHotspot{Key: h.Key, Kind: h.Kind, Name: h.Name, File: h.File,
			StartLine: h.StartLine, EndLine: h.EndLine, Complexity: h.Complexity, Nesting: h.Nesting,
			FileCommits: h.Commits, Score: h.Score})
	}
	return out, nil
}

// Hubs are the components everything flows through.
func (s *Service) Hubs(ctx context.Context, r server.GraphRepo, p api.ListGraphHubsParams) (api.GraphNodeList, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphNodeList{}, err
	}
	return cached(ctx, s, hubsKind, c, params(p), func(ctx context.Context) (api.GraphNodeList, codegraph.Graph, error) {
		g, ns, err := s.graph.Hubs(ctx, c.Caller, c.ref, p.Limit, p.IncludeFiles, p.IncludePlumbing, p.ByDegree)
		if err != nil {
			return api.GraphNodeList{}, g, mapErr(err)
		}
		return api.GraphNodeList{Ref: g.Ref, CommitId: g.HeadCommit, Nodes: nodes(ns)}, g, nil
	})
}

// Communities are the graph's communities, largest first.
func (s *Service) Communities(ctx context.Context, r server.GraphRepo, p api.ListGraphCommunitiesParams) (api.GraphCommunityList, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphCommunityList{}, err
	}
	return cached(ctx, s, communitiesKind, c, params(p), func(ctx context.Context) (api.GraphCommunityList, codegraph.Graph, error) {
		g, cs, err := s.graph.Communities(ctx, c.Caller, c.ref, p.Limit)
		if err != nil {
			return api.GraphCommunityList{}, g, mapErr(err)
		}
		out := api.GraphCommunityList{Ref: g.Ref, CommitId: g.HeadCommit, Communities: make([]api.GraphCommunity, 0, len(cs))}
		for _, cm := range cs {
			x := community(cm)
			x.Top = cm.Top
			out.Communities = append(out.Communities, x)
		}
		return out, g, nil
	})
}

// Community is one community's members and the communities it links to.
func (s *Service) Community(ctx context.Context, r server.GraphRepo, id int, p api.GetGraphCommunityParams) (api.GraphCommunityDetail, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphCommunityDetail{}, err
	}
	g, d, err := s.graph.Community(ctx, c.Caller, c.ref, &id, "", p.Limit)
	if err != nil {
		if errors.Is(mapErr(err), server.ErrNoNode) {
			return api.GraphCommunityDetail{}, &server.GraphNotFound{Msg: fmt.Sprintf("The graph has no community %d.", id)}
		}
		return api.GraphCommunityDetail{}, mapErr(err)
	}
	out := api.GraphCommunityDetail{Ref: g.Ref, CommitId: g.HeadCommit, Community: community(d.Community),
		Members: nodes(d.Members), Linked: make([]api.GraphLinkedCommunity, 0, len(d.Linked)), Capped: d.Capped}
	for _, l := range d.Linked {
		out.Linked = append(out.Linked, api.GraphLinkedCommunity{Id: l.ID, Label: l.Label, Size: l.Size, Edges: l.Edges})
	}
	return out, nil
}

// Cycles are the graph's import cycles, largest first.
func (s *Service) Cycles(ctx context.Context, r server.GraphRepo, p api.ListGraphCyclesParams) (api.GraphCycleList, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphCycleList{}, err
	}
	return cached(ctx, s, cyclesKind, c, params(p), func(ctx context.Context) (api.GraphCycleList, codegraph.Graph, error) {
		g, cs, total, err := s.graph.Cycles(ctx, c.Caller, c.ref, p.Limit)
		if err != nil {
			return api.GraphCycleList{}, g, mapErr(err)
		}
		out := api.GraphCycleList{Ref: g.Ref, CommitId: g.HeadCommit, Total: total, Cycles: make([]api.GraphCycle, 0, len(cs))}
		for _, cy := range cs {
			out.Cycles = append(out.Cycles, cycle(cy))
		}
		return out, g, nil
	})
}

// Query answers a question with the relevant part of the graph.
func (s *Service) Query(ctx context.Context, r server.GraphRepo, p api.QueryGraphParams) (api.GraphQueryResult, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphQueryResult{}, err
	}
	g, q, err := s.graph.Query(s.withRepo(ctx, r), c.Caller, c.ref, codegraph.QueryInput{Query: p.Q, Budget: p.Budget,
		Depth: p.Depth, EdgeKinds: p.EdgeKind, HubPercentile: float64(p.HubPercentile), IncludeDocs: p.IncludeDocs,
		Mode: string(p.Mode), Snippets: p.Snippets})
	if err != nil {
		return api.GraphQueryResult{}, mapErr(err)
	}
	out := api.GraphQueryResult{Ref: g.Ref, CommitId: g.HeadCommit, Text: q.Text, Seeds: make([]api.GraphQuerySeed, 0, len(q.Seeds)),
		Nodes: q.Nodes, Edges: q.Edges, Tokens: q.Tokens, Capped: q.Capped, Semantic: q.Semantic, Snippets: q.Snippets,
		SourceNote: q.SourceNote}
	for _, sd := range q.Seeds {
		out.Seeds = append(out.Seeds, api.GraphQuerySeed{Key: sd.Key, Match: sd.Match, Score: sd.Score})
	}
	return out, nil
}

// Source is a node's text at the graph's commit, read from gitdb.
func (s *Service) Source(ctx context.Context, r server.GraphRepo, key string, p api.GetGraphSourceParams) (api.GraphSource, error) {
	c, err := read(r, p.Ref, p.Dependency)
	if err != nil {
		return api.GraphSource{}, err
	}
	g, t, err := s.graph.Source(s.withRepo(ctx, r), c.Caller, c.ref, codegraph.SourceInput{Node: key, Context: p.Context,
		MaxChars: p.MaxChars})
	if err != nil {
		if u := (*codegraph.ErrSourceUnavailable)(nil); errors.As(err, &u) {
			return api.GraphSource{}, &server.GraphNotFound{Msg: u.Msg}
		}
		return api.GraphSource{}, c.mapErr(err)
	}
	return api.GraphSource{Ref: g.Ref, CommitId: g.HeadCommit, Key: t.Key, Kind: t.Kind, Title: t.Title, File: t.File,
		StartLine: max(t.Start, 1), EndLine: max(t.End, 1), Text: t.Text, Truncated: t.Truncated, Note: t.Note}, nil
}

// callerRef is a read's caller and the graph it reads.
type callerRef struct {
	Caller access.Caller
	ref    codegraph.GraphRef
}

// mapErr is mapErr, saying which dependency graph a read of one lacks the
// node in.
func (c callerRef) mapErr(err error) error {
	err = mapErr(err)
	if c.ref.Dependency != "" && errors.Is(err, server.ErrNoNode) {
		return &server.GraphNotFound{Msg: c.ref.Dependency + "'s graph has no such node."}
	}
	return err
}

// maxSourceFile bounds a file read from gitdb for a graph's source: larger
// files are never extracted, so the graph has no declarations in them.
const maxSourceFile = 4 << 20

type repoKeyCtx struct{}

// withRepo carries r to readFile, which codegraph calls deep inside a read
// with only the commit and path.
func (s *Service) withRepo(ctx context.Context, r server.GraphRepo) context.Context {
	return context.WithValue(ctx, repoKeyCtx{}, r.RepoKey)
}

// readFile reads a graph's file from gitdb (codegraph.Service.Files).
func (s *Service) readFile(ctx context.Context, commit, path string) (string, error) {
	repo, ok := ctx.Value(repoKeyCtx{}).(server.RepoKey)
	if !ok || commit == "" {
		return "", &codegraph.ErrSourceUnavailable{Msg: "the graph's source can't be read here"}
	}
	rd, size, _, err := s.git.RawBlob(ctx, repo, commit, path)
	if err != nil {
		return "", &codegraph.ErrSourceUnavailable{Msg: fmt.Sprintf("%s can't be read at %s: %v", path, commit, err)}
	}
	if size > maxSourceFile {
		return "", &codegraph.ErrSourceUnavailable{Msg: fmt.Sprintf("%s is too large to show (%d bytes)", path, size)}
	}
	b, err := io.ReadAll(io.LimitReader(rd, maxSourceFile+1))
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
		return "", &codegraph.ErrSourceUnavailable{Msg: fmt.Sprintf("%s is not text", path)}
	}
	return string(b), nil
}

// inlineSource sets each of ns's source, as Codeboard's include_source
// did, within one budget of chars spent in order, and says why any came
// without. A listing's file nodes get none, unless files: one file would
// spend the budget meant for its declarations.
func (s *Service) inlineSource(ctx context.Context, r server.GraphRepo, c callerRef, g codegraph.Graph, chars int,
	ns []api.GraphNode, files bool) (string, error) {
	keys := make([]string, 0, len(ns))
	for _, n := range ns {
		if n.Kind != "file" || files {
			keys = append(keys, n.Key)
		}
	}
	src, note, err := s.graph.NodeSources(s.withRepo(ctx, r), c.Caller, c.ref, g.ID, keys, chars)
	if err != nil {
		return "", c.mapErr(err)
	}
	for i := range ns {
		if t, ok := src[ns[i].Key]; ok {
			ns[i].Source = api.GraphInlineSource{StartLine: max(t.Start, 1), EndLine: max(t.End, 1), Text: t.Text, Truncated: t.Truncated}
		}
	}
	return note, nil
}

// NodeFiles is the file each of keys lives in, in the branch's graph;
// keys it doesn't have are left out.
func (s *Service) NodeFiles(ctx context.Context, r server.GraphRepo, ref string, keys []string) (map[string]string, error) {
	c, err := read(r, ref, "")
	if err != nil {
		return nil, err
	}
	out, err := s.graph.NodeFiles(ctx, c.Caller, c.ref, keys)
	if err != nil {
		return nil, c.mapErr(err)
	}
	return out, nil
}
