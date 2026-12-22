package integration

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestDependencyGraphProjection: the dependency tier is its own pgGraph
// graph (migrations 00055, 00056). The graph worker maintains it apart
// from the default graph; reads of a dependency graph select it, and a
// tenant read on the same connection selects the default graph back; each
// graph's staleness follows its own projection.
func TestDependencyGraphProjection(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	if _, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	cobra := writeModule(t, map[string]string{
		"go.mod":     "module github.com/spf13/cobra\n\ngo 1.21\n",
		"command.go": "package cobra\n\n// Command is a command.\ntype Command struct {\n\tRunE func() error\n}\n\n// Execute runs it.\nfunc (c *Command) Execute() error { return c.RunE() }\n",
	})
	main := goFile("main.go", []string{"main", "helper"}, map[string]string{"main": "main.go::helper"})
	main.ExternalRefs = []codegraph.ExternalRef{{Src: "main.go::main", Kind: "calls", Ecosystem: "go", Package: "github.com/spf13/cobra",
		Version: "v1.8.1", Target: ".::Command.Execute", Line: 3}}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{main}})
	fetchDependencies(t, f.db)
	w := &reference.Worker{Pool: f.db.Reference, Fetcher: &fakeModules{t: t, dirs: map[string]string{"github.com/spf13/cobra@v1.8.1": cobra}}}
	if pass, err := w.RunOnce(ctx); err != nil || pass.Fetched != 1 {
		t.Fatalf("reference worker: %+v %v", pass, err)
	}

	// The tier's rows are in its partition, the tenant's in the other.
	var tierNodes, tenantNodes int
	if err := f.db.Admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM code_nodes_reference), (SELECT count(*) FROM code_nodes_tenant)`).
		Scan(&tierNodes, &tenantNodes); err != nil || tierNodes == 0 || tenantNodes == 0 {
		t.Fatalf("partitions: %d tier nodes, %d tenant nodes, %v", tierNodes, tenantNodes, err)
	}

	worker := codegraph.NewMaintainer(f.db.Graph)
	t.Cleanup(worker.Close)
	pass := func() codegraph.PassResult {
		t.Helper()
		res, err := worker.RunOnce(ctx)
		if err != nil {
			t.Fatalf("graph worker pass: %v", err)
		}
		return res
	}
	if res := pass(); !res.ReferenceMaintained {
		t.Fatalf("first pass did not maintain the reference graph: %+v", res)
	}
	if res := pass(); res.ReferenceMaintained || res.ReferencePendingRows != 0 {
		t.Errorf("a pass with the tier unchanged maintained it again: %+v", res)
	}

	// Reads as production makes them, the dependency reads on a pool of one
	// connection, so a dependency read and a tenant read share a backend.
	if _, err := f.db.Admin.Exec(ctx, fmt.Sprintf(`ALTER ROLE %s IN DATABASE %s SET codeboard.graph_freshness = 'off'`, testdb.AppUser, f.db.Name)); err != nil {
		t.Fatal(err)
	}
	app := f.db.Connect(t, testdb.AppUser, nil)
	cfg := app.Config() // a copy
	cfg.MaxConns, cfg.MinConns = 1, 0
	one, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Close)
	graphs := codegraph.NewService(app, f.svc)
	graphs.DependencyPool = one
	onOne := codegraph.NewService(one, f.svc)
	dep := codegraph.GraphRef{Dependency: "go:github.com/spf13/cobra@v1.8.1"}
	tenant := codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "payments-api"}

	depRead := func(svc *codegraph.Service) (int, bool) {
		t.Helper()
		_, sg, err := svc.Traverse(ctx, f.writer, dep, ".::Command.Execute", 2, "any", nil, 50)
		if err != nil {
			t.Fatalf("dependency traverse: %v", err)
		}
		return len(sg.Nodes), sg.Stale
	}
	tenantRead := func(svc *codegraph.Service) ([]string, bool) {
		t.Helper()
		_, sg, err := svc.Traverse(ctx, f.writer, tenant, "main.go::main", 1, "out", []string{"calls"}, 50)
		if err != nil {
			t.Fatalf("tenant traverse: %v", err)
		}
		var keys []string
		for _, n := range sg.Nodes {
			keys = append(keys, n.Key)
		}
		return keys, sg.Stale
	}
	for i := 0; i < 2; i++ {
		if n, stale := depRead(graphs); n < 2 || stale {
			t.Errorf("round %d: dependency traverse reached %d nodes, stale %v; want the type and its method, fresh", i, n, stale)
		}
		if keys, stale := tenantRead(onOne); len(keys) != 2 || stale {
			t.Errorf("round %d: tenant traverse on the dependency connection = %v, stale %v; want main and helper, fresh", i, keys, stale)
		}
	}
	if _, p, err := graphs.ShortestPath(ctx, f.writer, dep, ".::Command.Execute", ".::Command", 0, nil, false); err != nil || !p.Found {
		t.Errorf("dependency path: %+v %v", p, err)
	}

	// A change to the tier makes its graphs stale, and only theirs, until
	// the graph worker maintains the reference graph.
	if _, err := f.db.Admin.Exec(ctx, `UPDATE code_edges SET confidence = confidence WHERE reference`); err != nil {
		t.Fatal(err)
	}
	if _, stale := depRead(graphs); !stale {
		t.Error("dependency graph not stale after a tier change")
	}
	if _, stale := tenantRead(graphs); stale {
		t.Error("tenant graph stale after a change to the tier only")
	}
	if res := pass(); !res.ReferenceMaintained {
		t.Errorf("pass after a tier change did not maintain the reference graph: %+v", res)
	}
	if _, stale := depRead(graphs); stale {
		t.Error("dependency graph still stale after the reference graph was maintained")
	}
}
