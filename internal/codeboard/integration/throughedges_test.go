package integration

import (
	"context"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
)

// TestThroughEdges: a tenant's callbacks handed to a dependency (an
// argument the dependency function calls, a field a function it calls
// invokes) become inferred calls edges in the tenant graph once the
// reference worker has the dependency, so graph_affected on the callback
// finds the tests that reach it only through the dependency.
func TestThroughEdges(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	if _, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	rpc := writeModule(t, map[string]string{
		"go.mod": "module example.com/rpc\n\ngo 1.21\n",
		"rpc.go": `package rpc

type Handler struct{ run func() error }

// NewUnaryHandler serves unary.
func NewUnaryHandler(procedure string, unary func() error) *Handler {
	h := &Handler{}
	h.run = func() error { return unary() }
	return h
}

// Command runs RunE.
type Command struct{ RunE func() error }

// Run runs c.
func Run(c *Command) error { return run(c) }

func run(c *Command) error { return c.RunE() }

// Ignore takes a callback and never calls it.
func Ignore(name string, f func() error) {}
`,
	})
	fake := &fakeModules{t: t, dirs: map[string]string{"example.com/rpc@v1.0.0": rpc}}

	app := writeModule(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.24\n\nrequire example.com/rpc v1.0.0\n",
		"server/server.go": `package server

import "example.com/rpc"

type Service interface{ Ingest() error }

type impl struct{}

func (impl) Ingest() error { return nil }

func New(s Service) *rpc.Handler { return rpc.NewUnaryHandler("/ingest", s.Ingest) }

func serve() error { return nil }

func Main() error {
	rpc.Ignore("x", serve)
	return rpc.Run(&rpc.Command{RunE: serve})
}
`,
		"server/server_test.go": `package server

import "testing"

func TestMain_(t *testing.T) { _ = Main() }

func TestNew(t *testing.T) { New(impl{}) }
`,
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	r := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version,
		Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Fetcher: fake}
	fetchDependencies(t, f.db)
	if pass, err := w.RunOnce(ctx); err != nil || pass.Fetched != 1 {
		t.Fatalf("worker: %+v %v", pass, err)
	}
	maintain := func() {
		t.Helper()
		if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	maintain()

	throughEdges := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		rows, err := f.db.Admin.Query(ctx, `
SELECT s.key, d.key, coalesce(v.key, '') FROM code_edges e
JOIN code_nodes s ON s.id = e.src JOIN code_nodes d ON d.id = e.dst
LEFT JOIN code_edge_vias ev ON ev.edge_id = e.id LEFT JOIN code_nodes v ON v.id = ev.via_node
WHERE e.graph_id = $1 AND e.origin_path = '.codeboard/through' AND e.kind = 'calls' AND e.provenance = 'inferred'`, r.GraphID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var s, d, v string
			if err := rows.Scan(&s, &d, &v); err != nil {
				t.Fatal(err)
			}
			out[s+" -> "+d] = v
		}
		return out
	}
	want := map[string]string{
		"server::New -> server::Service.Ingest": ".::NewUnaryHandler",
		"server::Main -> server::serve":         ".::Run",
	}
	got := throughEdges()
	if len(got) != len(want) {
		t.Errorf("through edges %v, want %v (Ignore never calls its callback)", got, want)
	}
	for e, via := range want {
		if got[e] != via {
			t.Errorf("through edge %s via %q, want via %s (all: %v)", e, got[e], via, got)
		}
	}

	// A calls-only path now runs from the caller into the callback. (Its
	// tests were already found: the binding site references the callback,
	// and graph_affected follows references.)
	ref := codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "app"}
	callsPath := func() bool {
		t.Helper()
		_, p, err := f.graphs.ShortestPath(ctx, f.writer, ref, "server::Main", "server::serve", 0, []string{"calls"}, true)
		if err != nil {
			t.Fatal(err)
		}
		return p.Found
	}
	if !callsPath() {
		t.Error("no calls path from Main to serve through rpc.Run")
	}
	_, im, err := f.graphs.Affected(ctx, f.writer, ref, "server::serve", 3, 100)
	if err != nil {
		t.Fatal(err)
	}
	var tests []string
	for _, tc := range im.Tests {
		tests = append(tests, tc.Key)
	}
	if !slices.Contains(tests, "server::TestMain_") {
		t.Errorf("tests affected by serve: %v, want TestMain_", tests)
	}

	// Recomputed, not accumulated.
	if _, err := f.db.Admin.Exec(ctx, `UPDATE code_graphs SET analytics_due = true WHERE id = $1`, r.GraphID); err != nil {
		t.Fatal(err)
	}
	maintain()
	if got := throughEdges(); len(got) != len(want) {
		t.Errorf("through edges after a second pass: %v", got)
	}

	// Without them, there is no calls path: the binding is a reference.
	if _, err := f.db.Admin.Exec(ctx, `DELETE FROM code_edges WHERE graph_id = $1 AND origin_path = '.codeboard/through'`, r.GraphID); err != nil {
		t.Fatal(err)
	}
	if callsPath() {
		t.Error("a calls path from Main to serve without through edges; the test proves nothing")
	}
}

// TestResolvedUsesWithoutCallbacks: resolving uses that can give no
// through edge (plain calls into a dependency that runs no callback, in a
// graph that hands none over) leaves the graph's analytics current, so
// its communities, layout and stored report are not recomputed every
// time the reference worker resolves uses.
func TestResolvedUsesWithoutCallbacks(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	if _, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	lib := writeModule(t, map[string]string{
		"go.mod": "module example.com/lib\n\ngo 1.21\n",
		"lib.go": "package lib\n\n// Sum adds.\nfunc Sum(a, b int) int { return a + b }\n",
	})
	app := writeModule(t, map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.21\n\nrequire example.com/lib v1.0.0\n",
		"main.go": "package main\n\nimport \"example.com/lib\"\n\nfunc main() { _ = lib.Sum(1, 2) }\n",
	})
	out, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	r := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: out.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	w := &reference.Worker{Pool: f.db.Reference, Fetcher: &fakeModules{t: t, dirs: map[string]string{"example.com/lib@v1.0.0": lib}}}
	fetchDependencies(t, f.db)
	pass, err := w.RunOnce(ctx)
	if err != nil || pass.Resolved == 0 {
		t.Fatalf("worker: %+v %v", pass, err)
	}
	var due bool
	if err := f.db.Admin.QueryRow(ctx, `SELECT analytics_due FROM code_graphs WHERE id = $1`, r.GraphID).Scan(&due); err != nil || due {
		t.Errorf("analytics due after resolving plain calls: %v %v", due, err)
	}
}
