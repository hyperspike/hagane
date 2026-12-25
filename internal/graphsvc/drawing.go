package graphsvc

import (
	"context"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/server"
)

// The whole-graph reads the SPA draws from: the layout the analytics
// stored, and how the communities connect.

// Layout is the branch's graph at its stored positions.
func (s *Service) Layout(ctx context.Context, r server.GraphRepo, p api.GetGraphLayoutParams) (api.GraphLayout, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphLayout{}, err
	}
	return cached(ctx, s, layoutKind, c, params(p), func(ctx context.Context) (api.GraphLayout, codegraph.Graph, error) {
		g, l, err := s.graph.Layout(ctx, c.Caller, c.ref, p.Limit)
		if err != nil {
			return api.GraphLayout{}, g, mapErr(err)
		}
		out := api.GraphLayout{Ref: g.Ref, CommitId: g.HeadCommit, AnalyticsPending: g.AnalyticsPending, Total: l.Total,
			Truncated: l.Truncated, Kinds: l.Kinds, Nodes: make([]api.GraphLayoutNode, 0, len(l.Nodes)),
			Edges: make([]api.GraphLayoutEdge, 0, len(l.Edges)), Communities: make([]api.GraphCommunity, 0, len(l.Communities))}
		if out.Kinds == nil {
			out.Kinds = []string{}
		}
		for _, n := range l.Nodes {
			out.Nodes = append(out.Nodes, api.GraphLayoutNode{Key: n.Key, Kind: n.Kind, Name: n.Name, File: n.File,
				Community: n.Community, Degree: n.Degree, HubScore: n.HubScore, X: n.X, Y: n.Y})
		}
		for _, e := range l.Edges {
			out.Edges = append(out.Edges, api.GraphLayoutEdge{S: e.S, T: e.T, K: e.K})
		}
		for _, cm := range l.Communities {
			out.Communities = append(out.Communities, community(cm))
		}
		return out, g, nil
	})
}

// CommunityLinks is the branch's largest communities and the edges
// between them.
func (s *Service) CommunityLinks(ctx context.Context, r server.GraphRepo, p api.GetGraphCommunityLinksParams) (api.GraphCommunityLinks, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphCommunityLinks{}, err
	}
	g, cg, err := s.graph.CommunityOverview(ctx, c.Caller, c.ref, p.Limit)
	if err != nil {
		return api.GraphCommunityLinks{}, mapErr(err)
	}
	out := api.GraphCommunityLinks{Ref: g.Ref, CommitId: g.HeadCommit, AnalyticsPending: g.AnalyticsPending, Total: cg.Total,
		Communities: make([]api.GraphCommunity, 0, len(cg.Communities)), Links: make([]api.GraphCommunityLink, 0, len(cg.Links))}
	for _, cm := range cg.Communities {
		out.Communities = append(out.Communities, community(cm))
	}
	out.Links = append(out.Links, linksByIndex(cg)...)
	return out, nil
}

// linksByIndex is cg's links with their ends as indexes in its
// communities, as the API names them (and as the layout's edges index its
// nodes); the graph names them by community id. A link to a community
// not listed is left out.
func linksByIndex(cg codegraph.CommunityGraph) []api.GraphCommunityLink {
	index := make(map[int]int, len(cg.Communities))
	for i, cm := range cg.Communities {
		index[cm.ID] = i
	}
	out := make([]api.GraphCommunityLink, 0, len(cg.Links))
	for _, l := range cg.Links {
		s, ok1 := index[l.Src]
		d, ok2 := index[l.Dst]
		if ok1 && ok2 {
			out = append(out, api.GraphCommunityLink{Src: s, Dst: d, Edges: l.Edges})
		}
	}
	return out
}
