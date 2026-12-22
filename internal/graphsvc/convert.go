package graphsvc

import (
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// These map codegraph's results onto the API's schemas
// (spec/components/graph.yaml). The API shows less than codegraph keeps:
// what a field isn't in the schema for is left out, not renamed.

func node(n codegraph.NodeView) api.GraphNode {
	out := api.GraphNode{Key: n.Key, Kind: n.Kind, Name: n.Name, QualifiedName: n.QualifiedName, File: n.File,
		Language: n.Language, StartLine: n.StartLine, EndLine: n.EndLine, Degree: n.Degree, HubScore: n.HubScore,
		Community: n.Community, Signature: n.Signature, Summary: n.Summary, Complexity: n.Complexity,
		UnlinkedCalls: n.UnlinkedCalls, Similarity: n.Similarity, Depth: n.Depth}
	if n.Test != nil {
		out.Test = api.GraphTestInfo{Kind: n.Test.Kind, Framework: n.Test.Framework}
	}
	return out
}

func nodes(ns []codegraph.NodeView) []api.GraphNode {
	out := make([]api.GraphNode, 0, len(ns))
	for _, n := range ns {
		out = append(out, node(n))
	}
	return out
}

func neighbor(n codegraph.Neighbor) api.GraphNeighbor {
	return api.GraphNeighbor{Direction: api.GraphNeighborDirection(n.Direction), EdgeKind: n.Kind,
		Provenance: api.GraphNeighborProvenance(n.Provenance), Line: n.Line, Node: node(n.Node)}
}

func community(c codegraph.Community) api.GraphCommunity {
	return api.GraphCommunity{Id: c.ID, Label: c.Label, Directory: c.Directory, Size: c.Size, Files: c.Files}
}

func endpoint(n codegraph.ReportNode) api.GraphEndpoint {
	return api.GraphEndpoint{Key: n.Key, Kind: n.Kind, File: n.File, Community: n.Community, CommunityLabel: n.Label}
}

func cycle(c codegraph.ImportCycle) api.GraphCycle {
	out := api.GraphCycle{Members: c.Members, Path: make([]api.GraphCycleHop, 0, len(c.Path))}
	if out.Members == nil {
		out.Members = []string{}
	}
	for _, h := range c.Path {
		out.Path = append(out.Path, api.GraphCycleHop{From: h.From, To: h.To, File: h.File, Line: h.Line})
	}
	return out
}

func stats(s codegraph.Stats) api.GraphStats {
	out := api.GraphStats{Files: s.Files, NodesByKind: s.Nodes}
	if out.NodesByKind == nil {
		out.NodesByKind = map[string]int64{}
	}
	for _, n := range s.Nodes {
		out.Nodes += n
	}
	for _, e := range s.Edges {
		out.Edges += e.Edges
	}
	return out
}

func report(g codegraph.Graph, r codegraph.Report) api.GraphReport {
	out := api.GraphReport{Ref: g.Ref, CommitId: g.HeadCommit, UpdatedAt: g.UpdatedAt,
		AnalyticsPending: g.AnalyticsPending, Refreshing: r.Refreshing, Stats: stats(r.Stats),
		Hubs: nodes(r.Hubs), Communities: make([]api.GraphCommunity, 0, len(r.Communities)),
		Surprises: make([]api.GraphSurprise, 0, len(r.Surprises)), ImportCycles: r.ImportCycles,
		Cycles: make([]api.GraphCycle, 0, len(r.Cycles))}
	for _, c := range r.Communities {
		out.Communities = append(out.Communities, community(c))
	}
	for _, s := range r.Surprises {
		out.Surprises = append(out.Surprises, api.GraphSurprise{Src: endpoint(s.Src), Dst: endpoint(s.Dst),
			EdgeKind: s.Kind, File: s.File, Line: s.Line, Why: s.Why})
	}
	for _, c := range r.Cycles {
		out.Cycles = append(out.Cycles, cycle(c))
	}
	return out
}

func impact(im codegraph.ChangeImpact) api.GraphImpact {
	out := api.GraphImpact{BaseRef: im.Base.Ref, BaseCommitId: im.Base.HeadCommit, Mode: api.GraphImpactMode(im.Mode),
		Files: len(im.Files), UnmatchedFiles: im.Unmatched, Changed: im.Changed, ChangedTop: nodes(im.ChangedTop),
		Dependents: im.Dependents, DependentFiles: fileImpacts(im.DependentFiles),
		Communities: make([]api.GraphCommunityImpact, 0, len(im.Communities)),
		Tests:       tests(im.Tests), TestRuns: testRuns(im.TestRuns), TestsCapped: im.TestsCapped,
		ChangesWith: partners(im.ChangesWith), Capped: im.Capped, Summary: im.Summary}
	if im.Head != nil {
		out.HeadRef = im.Head.Ref
	}
	for _, c := range im.Communities {
		out.Communities = append(out.Communities, api.GraphCommunityImpact{Id: c.ID, Label: c.Label,
			Changed: c.Changed, Dependents: c.Dependents})
	}
	return out
}

func fileImpacts(fs []codegraph.FileImpact) []api.GraphFileImpact {
	out := make([]api.GraphFileImpact, 0, len(fs))
	for _, f := range fs {
		out = append(out, api.GraphFileImpact{Path: f.Path, Nodes: f.Nodes})
	}
	return out
}

func tests(ts []codegraph.TestCase) []api.GraphTestCase {
	out := make([]api.GraphTestCase, 0, len(ts))
	for _, t := range ts {
		out = append(out, api.GraphTestCase{Key: t.Key, Name: t.Name, File: t.File, Kind: t.Kind,
			Framework: t.Framework, Depth: t.Depth})
	}
	return out
}

func testRuns(rs []codegraph.TestRun) []api.GraphTestRun {
	out := make([]api.GraphTestRun, 0, len(rs))
	for _, t := range rs {
		out = append(out, api.GraphTestRun{Framework: t.Framework, Tests: t.Tests, Command: t.Command})
	}
	return out
}

func partners(ps []codegraph.ChangePartner) []api.GraphChangePartner {
	out := make([]api.GraphChangePartner, 0, len(ps))
	for _, p := range ps {
		out = append(out, api.GraphChangePartner{File: p.File, Partner: p.Partner, Confidence: p.Confidence})
	}
	return out
}
