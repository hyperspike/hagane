package integration

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestGraphReadsLastProjection: in production, graph reads use the
// projection the last graph.maintenance() built (migration 00053), not a
// replay of what changed since. A read after an ingest and before
// maintenance misses the new code and says so (stale); after maintenance
// it has it and is not stale. Test databases apply pending changes
// (testdb), so this test turns that off for its own connections.
func TestGraphReadsLastProjection(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	// The graph worker's pass: it refreshes the graphs an ingest marked
	// due, maintains the projection and records how far it reaches.
	worker := codegraph.NewMaintainer(f.db.Graph)
	t.Cleanup(worker.Close)
	maintain := func() {
		t.Helper()
		res, err := worker.RunOnce(ctx)
		if err != nil || !res.Maintained {
			t.Fatalf("graph worker pass: maintained %v, %v", res.Maintained, err)
		}
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{
		goFile("main.go", []string{"main", "helper"}, map[string]string{"main": "main.go::helper"}),
	}})
	maintain()

	// Connections that read as production does.
	if _, err := f.db.Admin.Exec(ctx, fmt.Sprintf(`ALTER ROLE %s IN DATABASE %s SET codeboard.graph_freshness = 'off'`, testdb.AppUser, f.db.Name)); err != nil {
		t.Fatal(err)
	}
	graphs := codegraph.NewService(f.db.Connect(t, testdb.AppUser, nil), f.svc)
	ref := codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "payments-api"}
	callees := func() ([]string, bool) {
		t.Helper()
		_, sg, err := graphs.Traverse(ctx, f.writer, ref, "main.go::main", 1, "out", []string{"calls"}, 50)
		if err != nil {
			t.Fatalf("traverse: %v", err)
		}
		var keys []string
		for _, n := range sg.Nodes {
			keys = append(keys, n.Key)
		}
		slices.Sort(keys)
		return keys, sg.Stale
	}
	path := func() (bool, bool) {
		t.Helper()
		_, p, err := graphs.ShortestPath(ctx, f.writer, ref, "main.go::main", "main.go::extra", 0, []string{"calls"}, true)
		if err != nil {
			t.Fatalf("path: %v", err)
		}
		return p.Found, p.Stale
	}

	if got, stale := callees(); stale || !slices.Equal(got, []string{"main.go::helper", "main.go::main"}) {
		t.Fatalf("after maintenance: callees %v, stale %v; want [helper main], not stale", got, stale)
	}

	// main now also calls extra. Until maintenance, reads use the old
	// topology and say they may lag.
	f.ingest(t, f.writer, codegraph.IngestInput{BaseCommit: c1, Commit: c2, Files: []codegraph.File{
		goFile("main.go", []string{"main", "helper", "extra"}, map[string]string{"main": "main.go::extra"}),
	}})
	if got, stale := callees(); !stale || slices.Contains(got, "main.go::extra") {
		t.Errorf("after an ingest, before maintenance: callees %v, stale %v; want the old callees, stale", got, stale)
	}
	if found, stale := path(); found || !stale {
		t.Errorf("after an ingest, before maintenance: path to extra found %v, stale %v; want not found, stale", found, stale)
	}
	_, im, err := graphs.Affected(ctx, f.writer, ref, "main.go::extra", 1, 50)
	if err != nil || !im.Stale {
		t.Errorf("affected before maintenance: stale %v, %v; want stale", im.Stale, err)
	}

	maintain()
	if got, stale := callees(); stale || !slices.Contains(got, "main.go::extra") {
		t.Errorf("after maintenance: callees %v, stale %v; want extra, not stale", got, stale)
	}
	if found, stale := path(); !found || stale {
		t.Errorf("after maintenance: path to extra found %v, stale %v; want found, not stale", found, stale)
	}
}
