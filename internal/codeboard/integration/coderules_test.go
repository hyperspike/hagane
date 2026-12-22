package integration

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rules"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestCodeGraphRules: graph_rules checks the rules a graph's own
// .codeboard/rules recorded, against its module graph, and with a
// baseline branch marks the violations that already exist there.
func TestCodeGraphRules(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	scope := "acme/platform/payments"
	goPkg := func(pkg, file string, imports ...string) codegraph.File {
		g := importer(file, "go", false, imports...)
		g.Nodes = append(g.Nodes, codegraph.Node{Key: pkg, Kind: "package", Name: pkg})
		g.Edges = append(g.Edges, codegraph.Edge{Src: pkg, Dst: file, Kind: "contains", Provenance: codegraph.ProvenanceExtracted, Confidence: 100})
		return g
	}
	ruleText := "allow db <- svc   # only the service layer opens the database\nforbid db -> svc\nforbid nosuch -> db\n"
	main := []codegraph.File{goPkg("db", "db/db.go"), goPkg("svc", "svc/svc.go", "db"), goPkg("cmd", "cmd/main.go", "db"), rules.File(ruleText)}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: main})
	feature := append([]codegraph.File{goPkg("api", "api/api.go", "db")}, main...)
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: "feature", Extractor: "codeboard/1", Commit: c2, Full: true, Files: feature})

	rep, err := f.graphs.Rules(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID(scope), Ref: "feature"}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if s := rep.Summary; s.Rules != 3 || s.Holds != 1 || s.Violated != 1 || s.Invalid != 1 || s.New != 2 {
		t.Fatalf("summary %+v; rules %+v", s, rep.Rules)
	}
	allow := rep.Rules[0]
	if allow.Reason != "only the service layer opens the database" || allow.Total != 2 ||
		allow.Violations[0].From != "api" || allow.Violations[0].Path[0].File != "api/api.go" {
		t.Fatalf("allow rule: %+v", allow)
	}

	base := ""
	rep, err = f.graphs.Rules(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID(scope), Ref: "feature"}, &base, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Baseline == nil || rep.Baseline.Ref != "main" || rep.Summary.New != 1 {
		t.Fatalf("against main: baseline %+v, summary %+v", rep.Baseline, rep.Summary)
	}
	if v := rep.Rules[0].Violations; len(v) != 2 || v[0].From != "api" || v[0].InBaseline || !v[1].InBaseline {
		t.Fatalf("against main, api -> db is new and cmd -> db existing: %+v", v)
	}

	_, r, err := f.graphs.GraphReport(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID(scope), Ref: "feature"})
	if err != nil || r.Rules == nil || r.Rules.Violated != 1 || len(r.Broken) != 2 {
		t.Fatalf("report rules: %+v %+v, %v", r.Rules, r.Broken, err)
	}
	if md := r.Markdown(codegraph.Graph{Repo: "r", Ref: "feature"}); !strings.Contains(md, "## Architecture rules") ||
		!strings.Contains(md, "3 rules: 1 hold, 1 violated, 1 invalid.") {
		t.Fatalf("markdown:\n%s", md)
	}

	// Declared components: svc may import db, cmd is in none, and api's
	// import of db is drift.
	compText := "component store db\ncomponent service svc\ncomponent edge api\ndepends service -> store\n"
	layered := []codegraph.File{goPkg("api", "api/api.go", "db"), goPkg("db", "db/db.go"), goPkg("svc", "svc/svc.go", "db"),
		goPkg("cmd", "cmd/main.go", "db"), rules.File(compText)}
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: "layered", Extractor: "codeboard/1", Commit: c2, Full: true, Files: layered})
	rep, err = f.graphs.Rules(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID(scope), Ref: "layered"}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if s := rep.Summary; s.Rules != 4 || s.Holds != 3 || s.Violated != 1 || !slices.Equal(rep.Unmapped, []string{"cmd"}) {
		t.Fatalf("components: summary %+v, unmapped %v, rules %+v", s, rep.Unmapped, rep.Rules)
	}
	if v := rep.Rules[2].Violations; len(v) != 1 || v[0].From != "api" || v[0].To != "db" || !strings.Contains(v[0].Why, "component store") {
		t.Fatalf("edge drift: %+v", rep.Rules[2])
	}
	if _, r, err := f.graphs.GraphReport(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID(scope), Ref: "layered"}); err != nil || r.Unmapped != 1 ||
		!strings.Contains(r.Markdown(codegraph.Graph{Repo: "r", Ref: "layered"}), "1 module belongs to no declared component") {
		t.Fatalf("report: %+v, %v", r.Rules, err)
	}

	outsider := f.member(t, "Billing writer", "acme/platform/billing", testdb.Writer, false)
	if _, err := f.graphs.Rules(ctx, outsider, codegraph.GraphRef{RepoID: testdb.RepoID(scope)}, nil, 0); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("sibling project: %v", err)
	}
}

// TestCodeGraphModuleDiff: graph_diff's module diagram compares two
// branches' module graphs, marks the modules a change touches (from its
// declarations, or the paths a pull request names) and the rules it breaks.
func TestCodeGraphModuleDiff(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	scope := "acme/platform/payments"
	goPkg := func(pkg, file string, imports ...string) codegraph.File {
		g := importer(file, "go", false, imports...)
		g.Nodes = append(g.Nodes, codegraph.Node{Key: pkg, Kind: "package", Name: pkg})
		g.Edges = append(g.Edges, codegraph.Edge{Src: pkg, Dst: file, Kind: "contains", Provenance: codegraph.ProvenanceExtracted, Confidence: 100})
		return g
	}
	ruleText := "allow db <- svc   # only the service layer opens the database\n"
	main := []codegraph.File{goPkg("db", "db/db.go"), goPkg("svc", "svc/svc.go", "db"), goPkg("old", "old/old.go", "svc"), rules.File(ruleText)}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: main})
	// The feature adds api, which imports db, and drops old.
	feature := []codegraph.File{goPkg("api", "api/api.go", "db"), goPkg("db", "db/db.go"), goPkg("svc", "svc/svc.go", "db"), rules.File(ruleText)}
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: "feature", Extractor: "codeboard/1", Commit: c2, Full: true, Files: feature})

	d, err := f.graphs.ModuleDiff(ctx, f.writer, testdb.RepoID(scope), "", "feature", []string{"svc/svc.go"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if d.Base.Ref != "main" || d.Head.Ref != "feature" || d.Warning != "" {
		t.Fatalf("graphs %s vs %s, warning %q", d.Base.Ref, d.Head.Ref, d.Warning)
	}
	status := map[string]string{}
	for _, m := range d.Modules {
		status[m.Key] = m.Status
	}
	want := map[string]string{"api": codegraph.DiffAdded, "old": codegraph.DiffRemoved, "db": codegraph.DiffUnchanged,
		"svc": codegraph.DiffChanged} // svc only through files
	if !maps.Equal(status, want) {
		t.Fatalf("modules %v, want %v", status, want)
	}
	if len(d.Introduced) != 1 || d.Introduced[0].From != "api" || d.Introduced[0].Reason != "only the service layer opens the database" {
		t.Fatalf("introduced %+v", d.Introduced)
	}
	var breaks, removed int
	for _, x := range d.Dependencies {
		if x.From == "api" && x.To == "db" && x.Status == codegraph.DiffAdded && len(x.Breaks) == 1 && x.File == "api/api.go" {
			breaks++
		}
		if x.From == "old" && x.To == "svc" && x.Status == codegraph.DiffRemoved {
			removed++
		}
	}
	if breaks != 1 || removed != 1 {
		t.Fatalf("dependencies %+v", d.Dependencies)
	}

	// Plain graph_diff and graph_impact report the same rule changes.
	gd, err := f.graphs.Diff(ctx, f.writer, testdb.RepoID(scope), "", "feature", 0)
	if err != nil || gd.Rules == nil || len(gd.Rules.Introduced) != 1 || gd.Rules.Introduced[0].From != "api" || len(gd.Rules.Fixed) != 0 {
		t.Fatalf("diff rules %+v, %v", gd.Rules, err)
	}
	im, err := f.graphs.Impact(ctx, f.writer, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Head: "feature"})
	if err != nil || im.Rules == nil || len(im.Rules.Introduced) != 1 || !strings.Contains(im.Summary, "1 violations introduced, 0 fixed") {
		t.Fatalf("impact rules %+v, %q, %v", im.Rules, im.Summary, err)
	}
	// graph_node on a package names the rules about it and its violations.
	_, nd, err := f.graphs.Node(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID(scope), Ref: "feature"}, "api", 0)
	if err != nil || len(nd.Rules) != 1 || nd.Rules[0].Status != codegraph.RuleViolated || nd.Rules[0].Involving != 1 {
		t.Fatalf("node rules %+v, %v", nd.Rules, err)
	}
	if _, nd, err := f.graphs.Node(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID(scope)}, "old", 0); err != nil || len(nd.Rules) != 0 {
		t.Fatalf("a module no rule names: %+v, %v", nd.Rules, err)
	}
	// Reversed, the violation is fixed.
	if gd, err := f.graphs.Diff(ctx, f.writer, testdb.RepoID(scope), "feature", "main", 0); err != nil || gd.Rules == nil || len(gd.Rules.Fixed) != 1 || len(gd.Rules.Introduced) != 0 {
		t.Fatalf("reversed diff rules %+v, %v", gd.Rules, err)
	}

	var invalid *access.ValidationError
	if _, err := f.graphs.ModuleDiff(ctx, f.writer, testdb.RepoID(scope), "main", "main", nil, 0); !errors.As(err, &invalid) {
		t.Errorf("same graph: %v", err)
	}
	outsider := f.member(t, "Billing writer", "acme/platform/billing", testdb.Writer, false)
	if _, err := f.graphs.ModuleDiff(ctx, outsider, testdb.RepoID(scope), "main", "feature", nil, 0); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("sibling project: %v", err)
	}
}

// TestCodeGraphIngestIntroducesViolation: an ingest reports the rule
// violations it introduced since the previous ingest of the branch, which
// the server signals to the syncer.
func TestCodeGraphIngestIntroducesViolation(t *testing.T) {
	f := newGraphFixture(t)
	goPkg := func(pkg, file string, imports ...string) codegraph.File {
		g := importer(file, "go", false, imports...)
		g.Nodes = append(g.Nodes, codegraph.Node{Key: pkg, Kind: "package", Name: pkg})
		g.Edges = append(g.Edges, codegraph.Edge{Src: pkg, Dst: file, Kind: "contains", Provenance: codegraph.ProvenanceExtracted, Confidence: 100})
		return g
	}
	ruleText := "forbid api -> db   # go through svc\n"
	res := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{
		goPkg("db", "db/db.go"), goPkg("svc", "svc/svc.go", "db"), goPkg("api", "api/api.go", "svc"), rules.File(ruleText)}})
	if len(res.RulesIntroduced) != 0 {
		t.Fatalf("first ingest: %+v", res.RulesIntroduced)
	}
	// api imports db directly; the transitive chain already existed, so the
	// violation key (api to db) is the same and nothing is new.
	res = f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Files: []codegraph.File{goPkg("api", "api/api.go", "svc", "db")}})
	if len(res.RulesIntroduced) != 0 {
		t.Fatalf("an existing violation by another path: %+v", res.RulesIntroduced)
	}
	// A new rule written in the same sync as the code it forbids.
	res = f.ingest(t, f.writer, codegraph.IngestInput{Commit: c3, BaseCommit: c2, Files: []codegraph.File{
		goPkg("db", "db/db.go", "api"), rules.File(ruleText + "acyclic *\n")}})
	if len(res.RulesIntroduced) != 1 || res.RulesIntroduced[0].Rule != "acyclic *" || len(res.RulesIntroduced[0].Members) == 0 {
		t.Fatalf("cycle: %+v", res.RulesIntroduced)
	}
	// Unchanged again: nothing new.
	res = f.ingest(t, f.writer, codegraph.IngestInput{Commit: c4, BaseCommit: c3, Files: []codegraph.File{goPkg("svc", "svc/svc.go", "db")}})
	if len(res.RulesIntroduced) != 0 {
		t.Fatalf("no change: %+v", res.RulesIntroduced)
	}
}

// TestCodeGraphReportComponentsAgainstCommunities: graph_report says when a
// declared component's code falls into several discovered communities.
func TestCodeGraphReportComponentsAgainstCommunities(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	// Three unconnected packages, each a package, a file and four calling
	// functions: three communities, all in one declared component.
	pkg := func(name string) codegraph.File {
		file := name + "/" + name + ".go"
		g := codegraph.File{Path: file, Language: "go", Nodes: []codegraph.Node{{Key: file, Kind: "file", Name: file},
			{Key: name, Kind: "package", Name: name}}}
		g.Edges = append(g.Edges, codegraph.Edge{Src: name, Dst: file, Kind: "contains", Provenance: codegraph.ProvenanceExtracted, Confidence: 100})
		for i := range 4 {
			key := fmt.Sprintf("%s::F%d", name, i)
			g.Nodes = append(g.Nodes, codegraph.Node{Key: key, Kind: "function", Name: fmt.Sprintf("F%d", i), StartLine: i + 1})
			g.Edges = append(g.Edges, codegraph.Edge{Src: file, Dst: key, Kind: "contains", Provenance: codegraph.ProvenanceExtracted, Confidence: 100})
			if i > 0 {
				g.Edges = append(g.Edges, codegraph.Edge{Src: fmt.Sprintf("%s::F%d", name, i-1), Dst: key, Kind: "calls",
					Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: i})
			}
		}
		return g
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{pkg("alpha"), pkg("beta"), pkg("gamma"),
		rules.File("component core alpha beta gamma\n")}})
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	g, r, err := f.graphs.GraphReport(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.ComponentSplits) != 1 || r.ComponentSplits[0].Component != "core" || r.ComponentSplits[0].Communities != 3 {
		t.Fatalf("splits %+v (communities %+v)", r.ComponentSplits, r.Communities)
	}
	if md := r.Markdown(g); !strings.Contains(md, "component `core` is split across 3 communities") {
		t.Fatalf("markdown:\n%s", md)
	}
}

// TestCodeGraphHotspotDiff: graph_diff between branches lists the
// hotspots a branch adds, makes more complex and fixes, by complexity.
func TestCodeGraphHotspotDiff(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	scope := "acme/platform/payments"
	file := func(path string, commits int, fns map[string]int) codegraph.File {
		g := codegraph.File{Path: path, Language: "go", Nodes: []codegraph.Node{{Key: path, Kind: "file", Name: path}}}
		line := 1
		for name, c := range fns {
			n := codegraph.Node{Key: path + "::" + name, Kind: "function", Name: name, StartLine: line, EndLine: line + 5}
			if c > 1 {
				n.Attrs = map[string]any{codegraph.AttrComplexity: c}
			}
			g.Nodes = append(g.Nodes, n)
			line += 10
		}
		return g
	}
	churn := func(paths ...string) codegraph.File {
		h := codegraph.File{Path: codegraph.HistoryPath}
		for _, p := range paths {
			h.Nodes = append(h.Nodes, codegraph.Node{Key: codegraph.ChurnKey(p), Kind: codegraph.ChurnKind, Name: p,
				Attrs: map[string]any{"commits": 8}})
		}
		return h
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{
		file("a.go", 8, map[string]int{"Grow": 12, "Simplify": 15, "Keep": 11, "Born": 4}),
		churn("a.go")}})
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: "feature", Extractor: "codeboard/1", Commit: c2, Full: true,
		Files: []codegraph.File{file("a.go", 8, map[string]int{"Grow": 18, "Simplify": 3, "Keep": 11, "Born": 14}), churn("a.go")}})
	d, err := f.graphs.Diff(ctx, f.writer, testdb.RepoID(scope), "", "feature", 0)
	if err != nil {
		t.Fatal(err)
	}
	h := d.Hotspots
	if h == nil || h.NewTotal != 1 || h.New[0].Key != "a.go::Born" || h.New[0].Before != 4 ||
		h.WorseTotal != 1 || h.Worse[0].Key != "a.go::Grow" || h.Worse[0].Before != 12 ||
		h.FixedTotal != 1 || h.Fixed[0].Key != "a.go::Simplify" || h.Fixed[0].Complexity != 3 {
		t.Fatalf("hotspots %+v", h)
	}
}

// TestCodeGraphRustCrateRules: graph_rules matches crate: patterns against
// the Rust files of each crate, found from the stored Cargo package nodes.
func TestCodeGraphRustCrateRules(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	manifest := func(dir, name string) codegraph.File {
		p := dir + "/Cargo.toml"
		return codegraph.File{Path: p, Language: "toml", Nodes: []codegraph.Node{{Key: p, Kind: "file", Name: "Cargo.toml"},
			{Key: p + "::" + name, Kind: "package", Name: name}}}
	}
	rs := func(path string, imports ...string) codegraph.File { return importer(path, "rust", false, imports...) }
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{
		manifest("crates/api", "api"), manifest("crates/db-store", "db-store"),
		rs("crates/api/src/lib.rs", "crates/api/src/routes.rs"), rs("crates/api/src/routes.rs", "crates/db-store/src/lib.rs"),
		rs("crates/db-store/src/lib.rs"),
		rules.File("forbid crate:api -> crate:db_store\nforbid crate:db-store -> crate:api\n")}})
	rep, err := f.graphs.Rules(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rules) != 2 || rep.Rules[0].Status != codegraph.RuleViolated || rep.Rules[0].Total != 2 || rep.Rules[1].Status != codegraph.RuleHolds {
		t.Fatalf("rules %+v", rep.Rules)
	}
}

// TestCodeGraphStdRules: graph_rules sees the standard library imports
// stored on Go file nodes as std:go: modules, and graph_cycles and module
// diffs do not.
func TestCodeGraphStdRules(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	gofile := func(pkg, p string, test bool, std ...string) codegraph.File {
		attrs := map[string]any{codegraph.AttrStdImports: std}
		if test {
			attrs["test"] = true
		}
		return codegraph.File{Path: p, Language: "go", Nodes: []codegraph.Node{{Key: pkg, Kind: "package", Name: path.Base(pkg)},
			{Key: p, Kind: "file", Name: path.Base(p), Attrs: attrs}},
			Edges: []codegraph.Edge{{Src: pkg, Dst: p, Kind: "contains", Provenance: codegraph.ProvenanceExtracted}}}
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{
		gofile("internal/mirror", "internal/mirror/m.go", false, "strings:3", "os/exec:4"),
		gofile("internal/shim", "internal/shim/s.go", false, "os/exec:2"),
		gofile("internal/api", "internal/api/a_test.go", true, "os/exec:5"),
		{Path: "tools/run.py", Language: "python", Nodes: []codegraph.Node{{Key: "tools/run.py", Kind: "file", Name: "run.py",
			Attrs: map[string]any{codegraph.AttrStdImports: []string{"subprocess:7"}}}}},
		{Path: "app/src/lib.rs", Language: "rust", Nodes: []codegraph.Node{{Key: "app/src/lib.rs", Kind: "file", Name: "lib.rs",
			Attrs: map[string]any{codegraph.AttrStdImports: []string{"std/process:1"}}}}},
		rules.File("allow std:go:os/exec <- internal/shim\nforbid internal/** -> std:go:unsafe\n" +
			"forbid tools/** -> std:python:**\nforbid app/** -> std:rust:std/process\n" +
			"forbid internal/** -> std:go:os/exec except internal/mirror internal/shim\n")}})
	rep, err := f.graphs.Rules(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	r := rep.Rules
	if len(r) != 5 || r[4].Status != codegraph.RuleHolds || len(r[4].Rule.Except) != 2 || r[2].Status != codegraph.RuleViolated || r[2].Violations[0].Path[0].Line != 7 || r[3].Status != codegraph.RuleViolated ||
		r[0].Status != codegraph.RuleViolated || r[0].Total != 1 || r[0].Violations[0].From != "internal/mirror" ||
		r[0].Violations[0].Path[0].File != "internal/mirror/m.go" || r[0].Violations[0].Path[0].Line != 4 || r[1].Status != codegraph.RuleHolds {
		t.Fatalf("rules %+v", r)
	}
}
