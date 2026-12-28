package server

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/sbom"
)

// FakeGraph stands in for the code graph until G4 serves it
// (docs/design/s5-graph.md): graphs put by hand, per repo and branch.
type FakeGraph struct {
	GraphReadsUnimplemented // its graphs answer the report, node and impact reads only
	mu                      sync.Mutex
	graphs                  map[string]FakeGraphData
}

// FakeGraphData is one branch's graph: its report, and the nodes and edges
// node reads answer from.
type FakeGraphData struct {
	Report   api.GraphReport
	Nodes    []api.GraphNode
	Edges    []FakeEdge
	Hotspots []string // keys
	// ChangesWith are pairs of files that usually change together.
	ChangesWith []api.GraphChangePartner
	// SBOM is what the SBOM read answers: its deps, edges, commit and
	// time (the server fills in the rest).
	SBOM sbom.Doc
	// Advisories is what the advisories read answers.
	Advisories api.GraphAdvisories
	// Findings is what the findings read answers, by category.
	Findings []api.GraphFinding
}

// FakeEdge is an edge between two nodes, by key.
type FakeEdge struct {
	Src, Dst   string
	Kind       string
	Provenance api.GraphNeighborProvenance // extracted when empty
	Line       int
}

// NewFakeGraph has no graphs.
func NewFakeGraph() *FakeGraph { return &FakeGraph{graphs: map[string]FakeGraphData{}} }

func fakeGraphKey(repo, branch string) string { return repo + "\x00" + branch }

// Put sets the graph of repo's branch (a Hagane repo id).
func (g *FakeGraph) Put(repo, branch string, d FakeGraphData) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.graphs[fakeGraphKey(repo, branch)] = d
}

// Branches lists the branches of repo it has graphs for, by name.
func (g *FakeGraph) Branches(_ context.Context, repo GraphRepo) (api.GraphBranchList, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := api.GraphBranchList{Branches: []api.GraphBranch{}}
	for k, d := range g.graphs {
		if branch, ok := strings.CutPrefix(k, fakeGraphKey(repo.ID, "")); ok {
			out.Branches = append(out.Branches, api.GraphBranch{Ref: branch, CommitId: d.Report.CommitId, UpdatedAt: d.Report.UpdatedAt,
				AnalyticsPending: d.Report.AnalyticsPending})
		}
	}
	slices.SortFunc(out.Branches, func(a, b api.GraphBranch) int { return strings.Compare(a.Ref, b.Ref) })
	return out, nil
}

func (g *FakeGraph) get(repo GraphRepo, branch string) (FakeGraphData, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	d, ok := g.graphs[fakeGraphKey(repo.ID, branch)]
	if !ok {
		return FakeGraphData{}, ErrNoGraph
	}
	return d, nil
}

// SBOM is the SBOM Put for the branch.
func (g *FakeGraph) SBOM(_ context.Context, repo GraphRepo, branch string) (sbom.Doc, error) {
	d, err := g.get(repo, branch)
	out := d.SBOM
	out.Ref = branch
	return out, err
}

// Advisories are the advisories Put for the branch, up to the limit.
func (g *FakeGraph) Advisories(_ context.Context, repo GraphRepo, p api.ListGraphAdvisoriesParams) (api.GraphAdvisories, error) {
	d, err := g.get(repo, p.Ref)
	out := d.Advisories
	out.Ref = p.Ref
	if p.Limit > 0 && len(out.Matches) > p.Limit {
		out.Matches, out.Truncated = out.Matches[:p.Limit], true
	}
	return out, err
}

// Findings is the findings Put for the branch, of p.Category when it's
// set, unsuppressed, at most p.Limit.
func (g *FakeGraph) Findings(_ context.Context, repo GraphRepo, p api.ListGraphFindingsParams) (api.GraphFindingList, error) {
	d, err := g.get(repo, p.Ref)
	out := api.GraphFindingList{Ref: p.Ref, CommitId: d.Report.CommitId, Findings: []api.GraphFinding{}}
	for _, f := range d.Findings {
		if (p.Category == "" || string(f.Category) == string(p.Category)) && !f.Suppressed && (p.Limit == 0 || len(out.Findings) < p.Limit) {
			out.Findings = append(out.Findings, f)
		}
	}
	return out, err
}

// Report is the report Put for the branch.
func (g *FakeGraph) Report(_ context.Context, repo GraphRepo, branch string, _ bool) (api.GraphReport, error) {
	d, err := g.get(repo, branch)
	return d.Report, err
}

// Node answers as codegraph.Service.Node does: up to limit edges each way,
// extracted before inferred, the busiest neighbours first.
func (g *FakeGraph) Node(_ context.Context, repo GraphRepo, key string, p api.GetGraphNodeParams) (api.GraphNodeDetail, error) {
	branch, limit := p.Ref, p.Limit
	d, err := g.get(repo, branch)
	if err != nil {
		return api.GraphNodeDetail{}, err
	}
	nodes := map[string]api.GraphNode{}
	for _, n := range d.Nodes {
		nodes[n.Key] = n
	}
	n, ok := nodes[key]
	if !ok {
		return api.GraphNodeDetail{}, ErrNoNode
	}
	var in, out []api.GraphNeighbor
	for _, e := range d.Edges {
		prov := cmp.Or(e.Provenance, api.GraphNeighborProvenanceExtracted)
		switch key {
		case e.Src:
			out = append(out, api.GraphNeighbor{Direction: api.GraphNeighborDirectionOut, EdgeKind: e.Kind, Provenance: prov, Line: e.Line, Node: nodes[e.Dst]})
		case e.Dst:
			in = append(in, api.GraphNeighbor{Direction: api.GraphNeighborDirectionIn, EdgeKind: e.Kind, Provenance: prov, Line: e.Line, Node: nodes[e.Src]})
		}
	}
	inferred := func(n api.GraphNeighbor) int {
		if n.Provenance == api.GraphNeighborProvenanceExtracted {
			return 0
		}
		return 1
	}
	order := func(a, b api.GraphNeighbor) int {
		return cmp.Or(cmp.Compare(inferred(a), inferred(b)), cmp.Compare(b.Node.Degree, a.Node.Degree), cmp.Compare(a.Node.Name, b.Node.Name))
	}
	slices.SortStableFunc(in, order)
	slices.SortStableFunc(out, order)
	det := api.GraphNodeDetail{Ref: d.Report.Ref, CommitId: d.Report.CommitId, Node: n, Hotspot: slices.Contains(d.Hotspots, key),
		MoreIncoming: len(in) > limit, MoreOutgoing: len(out) > limit}
	det.Neighbors = append(out[:min(limit, len(out))], in[:min(limit, len(in))]...)
	if n.Community != nil {
		for _, c := range d.Report.Communities {
			if c.Id == *n.Community {
				det.Community = c
			}
		}
	}
	return det, nil
}

// fakeImpactDepth is how far Impact follows dependents, as
// codegraph.Service.Impact's default depth.
const fakeImpactDepth = 2

// Impact answers as codegraph.Service.Impact does, simply: every node in a
// changed file is changed (files mode; graph mode, when the head has a
// graph, counts the same here), its dependents are the nodes with edges
// into it within fakeImpactDepth hops, outside the changed files, and the
// tests are the test nodes among them.
func (g *FakeGraph) Impact(_ context.Context, repo GraphRepo, in GraphImpactInput) (api.GraphImpact, error) {
	d, err := g.get(repo, in.Base)
	if err != nil {
		return api.GraphImpact{}, err
	}
	im := api.GraphImpact{BaseRef: in.Base, BaseCommitId: d.Report.CommitId, Mode: api.Files,
		ChangedTop: []api.GraphNode{}, DependentFiles: []api.GraphFileImpact{}, Communities: []api.GraphCommunityImpact{},
		Tests: []api.GraphTestCase{}, TestRuns: []api.GraphTestRun{}, ChangesWith: []api.GraphChangePartner{}}
	if in.Head != "" {
		if _, err := g.get(repo, in.Head); err == nil {
			im.Mode, im.HeadRef = api.Graph, in.Head
		}
	}
	changedFile := map[string]bool{}
	for _, f := range in.Files {
		changedFile[f] = true
	}
	nodes := map[string]api.GraphNode{}
	known := map[string]bool{}
	for _, n := range d.Nodes {
		nodes[n.Key] = n
		known[n.File] = true
	}
	for f := range changedFile {
		if known[f] {
			im.Files++
		} else {
			im.UnmatchedFiles++
		}
	}
	depth := map[string]int{}
	var frontier []string
	for _, n := range d.Nodes {
		if changedFile[n.File] {
			depth[n.Key] = 0
			frontier = append(frontier, n.Key)
			im.ChangedTop = append(im.ChangedTop, n)
		}
	}
	im.Changed = len(im.ChangedTop)
	slices.SortFunc(im.ChangedTop, func(a, b api.GraphNode) int {
		return cmp.Or(cmp.Compare(b.Degree, a.Degree), cmp.Compare(a.Name, b.Name))
	})
	for hop := 1; hop <= fakeImpactDepth && len(frontier) > 0; hop++ {
		var next []string
		for _, e := range d.Edges {
			if e.Kind == "contains" || !slices.Contains(frontier, e.Dst) {
				continue
			}
			if _, seen := depth[e.Src]; !seen {
				depth[e.Src] = hop
				next = append(next, e.Src)
			}
		}
		frontier = next
	}
	perFile := map[string]int{}
	type counts struct{ changed, dependents int }
	perCommunity := map[int]*counts{}
	bump := func(n api.GraphNode) *counts {
		if n.Community == nil {
			return &counts{}
		}
		c := perCommunity[*n.Community]
		if c == nil {
			c = &counts{}
			perCommunity[*n.Community] = c
		}
		return c
	}
	runs := map[string]int{}
	for key, hops := range depth {
		n := nodes[key]
		if hops == 0 {
			bump(n).changed++
		} else if !changedFile[n.File] {
			im.Dependents++
			perFile[n.File]++
			bump(n).dependents++
		}
		if n.Test.Kind != "" {
			im.Tests = append(im.Tests, api.GraphTestCase{Key: n.Key, Name: n.Name, File: n.File, Kind: n.Test.Kind, Framework: n.Test.Framework, Depth: &hops})
			runs[n.Test.Framework]++
		}
	}
	for f, c := range perFile {
		im.DependentFiles = append(im.DependentFiles, api.GraphFileImpact{Path: f, Nodes: c})
	}
	slices.SortFunc(im.DependentFiles, func(a, b api.GraphFileImpact) int {
		return cmp.Or(cmp.Compare(b.Nodes, a.Nodes), cmp.Compare(a.Path, b.Path))
	})
	slices.SortFunc(im.Tests, func(a, b api.GraphTestCase) int {
		return cmp.Or(cmp.Compare(*a.Depth, *b.Depth), cmp.Compare(a.Name, b.Name))
	})
	for fw, n := range runs {
		im.TestRuns = append(im.TestRuns, api.GraphTestRun{Framework: fw, Tests: n, Command: "go test -run '^(" + testNames(im.Tests) + ")$' ./..."})
	}
	for _, c := range d.Report.Communities {
		if k := perCommunity[c.Id]; k != nil {
			im.Communities = append(im.Communities, api.GraphCommunityImpact{Id: c.Id, Label: c.Label, Changed: k.changed, Dependents: k.dependents})
		}
	}
	for _, p := range d.ChangesWith {
		if changedFile[p.File] && !changedFile[p.Partner] {
			im.ChangesWith = append(im.ChangesWith, p)
		}
	}
	n := func(c int, what string) string {
		if c == 1 {
			return "1 " + what
		}
		return fmt.Sprintf("%d %ss", c, what)
	}
	im.Summary = fmt.Sprintf("Changes %s in %s; %s in %s depend on them, and %s.",
		n(im.Changed, "declaration"), n(im.Files, "file"), n(im.Dependents, "declaration"), n(len(im.DependentFiles), "other file"), n(len(im.Tests), "test"))
	return im, nil
}

func testNames(ts []api.GraphTestCase) string {
	names := make([]string, len(ts))
	for i, t := range ts {
		names[i] = t.Name
	}
	return strings.Join(names, "|")
}

// sampleKey is a sample node's key: stable, so links survive a restart.
func sampleKey(name string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("hagane-sample-graph:"+name)).String()
}

// SampleGraph is a small Go service's graph, for the fixture's
// acme/widgets: enough to fill every part of the Graph tab and the symbol
// pages.
func SampleGraph(branch, commit string, at time.Time) FakeGraphData {
	f32 := func(v float32) *float32 { return &v }
	i := func(v int) *int { return &v }
	node := func(kind, name, qual, file string, start, end, degree int, score float32, community int) api.GraphNode {
		n := api.GraphNode{Key: sampleKey(qual), Kind: kind, Name: name, QualifiedName: qual, File: file, Language: "go", StartLine: start, EndLine: end, Degree: degree, Community: i(community)}
		if score > 0 {
			n.HubScore = f32(score)
		}
		return n
	}
	widget := node("type", "Widget", "widgets/internal/widget.Widget", "internal/widget/widget.go", 12, 31, 48, 9.4, 0)
	widget.Signature = "type Widget struct"
	widget.Summary = "Widget is a part in the catalogue, with its kind and price."
	validate := node("function", "Validate", "widgets/internal/widget.Validate", "internal/widget/validate.go", 7, 39, 15, 2.7, 0)
	validate.Signature = "func Validate(ctx context.Context, w *Widget) error"
	validate.Summary = "Validate checks a widget before it is stored."
	validate.Complexity = 14
	kind := node("type", "Kind", "widgets/internal/widget.Kind", "internal/widget/widget.go", 5, 10, 9, 1.4, 0)
	kind.Signature = "type Kind string"
	open := node("function", "Open", "widgets/internal/store.Open", "internal/store/store.go", 22, 61, 31, 6.1, 1)
	open.Signature = "func Open(ctx context.Context, dsn string) (Store, error)"
	open.Summary = "Open connects to the database and returns its Store."
	open.UnlinkedCalls = 2
	store := node("interface", "Store", "widgets/internal/store.Store", "internal/store/store.go", 9, 18, 22, 4.2, 1)
	store.Signature = "type Store interface"
	pg := node("type", "pgStore", "widgets/internal/store.pgStore", "internal/store/pg.go", 14, 20, 12, 1.9, 1)
	get := node("method", "Get", "widgets/internal/store.(*pgStore).Get", "internal/store/pg.go", 40, 58, 7, 1.2, 1)
	get.Signature = "func (s *pgStore) Get(ctx context.Context, id string) (*widget.Widget, error)"
	handle := node("method", "Handle", "widgets/internal/api.(*Server).Handle", "internal/api/server.go", 40, 88, 27, 4.8, 2)
	handle.Signature = "func (s *Server) Handle(w http.ResponseWriter, r *http.Request)"
	handle.Complexity = 11
	server := node("type", "Server", "widgets/internal/api.Server", "internal/api/server.go", 18, 24, 14, 2.2, 2)
	route := node("route", "GET /widgets/{id}", "GET /widgets/{id}", "internal/api/routes.go", 14, 0, 6, 1.6, 2)
	route.QualifiedName = ""
	mainFn := node("function", "main", "widgets/cmd/widgets.main", "cmd/widgets/main.go", 11, 40, 5, 0.8, 3)
	testValidate := node("function", "TestValidate", "widgets/internal/widget.TestValidate", "internal/widget/validate_test.go", 9, 44, 3, 0, 0)
	testValidate.Test = api.GraphTestInfo{Kind: "test", Framework: "go test"}
	testOpen := node("function", "TestOpen", "widgets/internal/store.TestOpen", "internal/store/store_test.go", 12, 30, 2, 0, 1)
	testOpen.Test = api.GraphTestInfo{Kind: "test", Framework: "go test"}

	e := func(src, dst api.GraphNode, kind string, line int) FakeEdge {
		return FakeEdge{Src: src.Key, Dst: dst.Key, Kind: kind, Line: line}
	}
	edges := []FakeEdge{
		e(route, handle, "routes_to", 14),
		e(handle, validate, "calls", 52),
		e(handle, widget, "references", 47),
		e(handle, store, "references", 44),
		{Src: handle.Key, Dst: get.Key, Kind: "calls", Provenance: api.GraphNeighborProvenanceInferred, Line: 60},
		e(server, store, "references", 20),
		e(validate, widget, "references", 7),
		e(validate, kind, "references", 21),
		e(validate, open, "calls", 33),
		e(widget, kind, "references", 14),
		e(pg, store, "implements", 14),
		e(get, widget, "references", 40),
		e(open, store, "references", 22),
		e(open, pg, "references", 55),
		e(mainFn, open, "calls", 23),
		e(mainFn, server, "references", 30),
		e(testValidate, validate, "tests", 9),
		e(testValidate, validate, "calls", 17),
		e(testOpen, open, "tests", 12),
		e(testOpen, open, "calls", 15),
	}
	hubs := []api.GraphNode{widget, open, handle, store, validate, route}
	end := func(n api.GraphNode, label string) api.GraphEndpoint {
		return api.GraphEndpoint{Key: n.Key, Kind: n.Kind, File: n.File, Community: *n.Community, CommunityLabel: label}
	}
	report := api.GraphReport{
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
			Src: end(validate, "internal/widget: Widget, Validate, Kind"), Dst: end(open, "internal/store: Open, Store, Tx"),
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
	return FakeGraphData{
		Report:   report,
		Nodes:    []api.GraphNode{widget, validate, kind, open, store, pg, get, handle, server, route, mainFn, testValidate, testOpen},
		Edges:    edges,
		Hotspots: []string{validate.Key},
		ChangesWith: []api.GraphChangePartner{
			{File: "internal/store/store.go", Partner: "internal/store/migrations.sql", Confidence: 80},
			{File: "internal/widget/widget.go", Partner: "internal/api/openapi.yaml", Confidence: 60},
		},
	}
}

// NodeFiles is the file of each of keys among the branch's nodes.
func (g *FakeGraph) NodeFiles(_ context.Context, repo GraphRepo, branch string, keys []string) (map[string]string, error) {
	d, err := g.get(repo, branch)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, n := range d.Nodes {
		if slices.Contains(keys, n.Key) {
			out[n.Key] = n.File
		}
	}
	return out, nil
}
