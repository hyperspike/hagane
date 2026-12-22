package server

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
)

// FakeGraph stands in for the code graph until G4 serves it
// (docs/design/s5-graph.md): reports put by hand, per repo and branch.
type FakeGraph struct {
	mu      sync.Mutex
	reports map[string]api.GraphReport
}

// NewFakeGraph has no graphs.
func NewFakeGraph() *FakeGraph { return &FakeGraph{reports: map[string]api.GraphReport{}} }

func fakeGraphKey(repo, branch string) string { return repo + "\x00" + branch }

// Put sets the report of repo's branch (a Hagane repo id).
func (g *FakeGraph) Put(repo, branch string, r api.GraphReport) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reports[fakeGraphKey(repo, branch)] = r
}

// Report is the report Put for the branch, or ErrNoGraph.
func (g *FakeGraph) Report(_ context.Context, repo RepoKey, branch string) (api.GraphReport, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, ok := g.reports[fakeGraphKey(repo.ID, branch)]
	if !ok {
		return api.GraphReport{}, ErrNoGraph
	}
	return r, nil
}

// SampleGraphReport is a small Go service's report, for the fixture's
// acme/widgets: enough to fill every part of the Graph tab.
func SampleGraphReport(branch, commit string, at time.Time) api.GraphReport {
	f32 := func(v float32) *float32 { return &v }
	i := func(v int) *int { return &v }
	key := func() string { return uuid.NewString() }
	hubs := []api.GraphNode{
		{Key: key(), Kind: "type", Name: "Widget", QualifiedName: "widgets/internal/widget.Widget", File: "internal/widget/widget.go", Language: "go", StartLine: 12, EndLine: 31, Degree: 48, HubScore: f32(9.4), Community: i(0)},
		{Key: key(), Kind: "function", Name: "Open", QualifiedName: "widgets/internal/store.Open", File: "internal/store/store.go", Language: "go", StartLine: 22, EndLine: 61, Degree: 31, HubScore: f32(6.1), Community: i(1)},
		{Key: key(), Kind: "method", Name: "Handle", QualifiedName: "widgets/internal/api.(*Server).Handle", File: "internal/api/server.go", Language: "go", StartLine: 40, EndLine: 88, Degree: 27, HubScore: f32(4.8), Community: i(2)},
		{Key: key(), Kind: "interface", Name: "Store", QualifiedName: "widgets/internal/store.Store", File: "internal/store/store.go", Language: "go", StartLine: 9, EndLine: 18, Degree: 22, HubScore: f32(4.2), Community: i(1)},
		{Key: key(), Kind: "function", Name: "Validate", QualifiedName: "widgets/internal/widget.Validate", File: "internal/widget/validate.go", Language: "go", StartLine: 7, EndLine: 39, Degree: 15, HubScore: f32(2.7), Community: i(0)},
		{Key: key(), Kind: "route", Name: "GET /widgets/{id}", File: "internal/api/routes.go", Language: "go", StartLine: 14, Degree: 6, HubScore: f32(1.6), Community: i(2)},
	}
	end := func(n api.GraphNode, label string) api.GraphEndpoint {
		return api.GraphEndpoint{Key: n.Key, Kind: n.Kind, File: n.File, Community: *n.Community, CommunityLabel: label}
	}
	return api.GraphReport{
		Ref: branch, CommitId: commit, UpdatedAt: at,
		Stats: api.GraphStats{Files: 42, Nodes: 618, Edges: 2203,
			NodesByKind: map[string]int64{"file": 42, "function": 211, "method": 164, "type": 71, "interface": 9, "field": 102, "route": 11, "test": 8}},
		Hubs: hubs,
		Communities: []api.GraphCommunity{
			{Id: 0, Label: "internal/widget: Widget, Validate, Kind", Directory: "internal/widget", Size: 233, Files: 14},
			{Id: 1, Label: "internal/store: Open, Store, Tx", Directory: "internal/store", Size: 198, Files: 12},
			{Id: 2, Label: "internal/api: Handle, Server, routes", Directory: "internal/api", Size: 141, Files: 11},
			{Id: 3, Label: "cmd/widgets: main, flags", Directory: "cmd/widgets", Size: 46, Files: 5},
		},
		Surprises: []api.GraphSurprise{{
			Src: end(hubs[4], "internal/widget: Widget, Validate, Kind"), Dst: end(hubs[1], "internal/store: Open, Store, Tx"),
			EdgeKind: "calls", File: "internal/widget/validate.go", Line: 33,
			Why: "Validate calls into the store, though the widget and store communities share 2 edges where 31 were expected.",
		}},
		ImportCycles: 1,
		Cycles: []api.GraphCycle{{
			Members: []string{"widgets/internal/api", "widgets/internal/widget"},
			Path: []api.GraphCycleHop{
				{From: "widgets/internal/api", To: "widgets/internal/widget", File: "internal/api/server.go", Line: 8},
				{From: "widgets/internal/widget", To: "widgets/internal/api", File: "internal/widget/errors.go", Line: 5},
			},
		}},
	}
}
