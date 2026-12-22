package integration

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// TestCodeGraphDrop: a maintainer drops one branch graph, then every branch
// of the repository. Dropped graphs are empty and unlisted, their history
// stays, and a client's next sync brings a graph back with a full ingest.
func TestCodeGraphDrop(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	const scope = "acme/platform/payments"
	maintainer := f.member(t, "Payments maintainer", scope, memory.RoleMaintainer, false)
	for _, ref := range []string{"main", "feature"} {
		f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: ref, Extractor: "codeboard/1",
			Commit: c1, Full: true, Files: repoV1()})
	}
	graphOf := func(ref string) codegraph.Graph {
		t.Helper()
		gs, err := f.graphs.ListGraphs(ctx, f.owner, scope)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range gs {
			if g.Ref == ref {
				return g
			}
		}
		return codegraph.Graph{}
	}
	main := graphOf("main")
	// A stored layout, as the graph worker writes it.
	ids := f.nodeIDs(t, f.owner, main.ID)
	if n, err := db.New(f.db.Graph).UpsertCodeGraphLayout(ctx, db.UpsertCodeGraphLayoutParams{
		NodeIds: slices.Collect(maps.Values(ids)), Xs: make([]float32, len(ids)), Ys: make([]float32, len(ids)), GraphID: main.ID}); err != nil || n != 1 {
		t.Fatalf("store layout: %d %v", n, err)
	}

	// Only a maintainer of the owning scope may drop.
	reader := f.member(t, "Payments reader", scope, memory.RoleReader, false)
	billing := f.member(t, "Billing maintainer", "acme/platform/billing", memory.RoleMaintainer, false)
	for _, c := range []struct {
		who  memory.Principal
		want error
	}{
		{reader, memory.ErrForbidden},
		{f.writer, memory.ErrForbidden},
		{billing, memory.ErrNotFound}, // sibling project: hidden, not forbidden
	} {
		if _, err := f.graphs.DropGraphs(ctx, c.who, scope, "payments-api", "main"); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.who.DisplayName, err, c.want)
		}
	}
	if _, err := f.graphs.DropGraphs(ctx, maintainer, scope, "payments-api", "nope"); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("unknown branch: got %v, want not found", err)
	}
	if _, err := f.graphs.DropGraphs(ctx, maintainer, scope, "", ""); err == nil {
		t.Error("drop without a repo accepted")
	}

	res, err := f.graphs.DropGraphs(ctx, maintainer, scope, "payments-api", "main")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Refs, []string{"main"}) || res.NodesDeleted != 7 {
		t.Fatalf("drop main: %+v", res)
	}
	if g := graphOf("main"); g.ID != [16]byte{} {
		t.Fatalf("dropped graph still listed: %+v", g)
	}
	if graphOf("feature").ID == [16]byte{} {
		t.Fatal("the other branch went too")
	}
	count := func(q string) int {
		t.Helper()
		var n int
		if err := f.db.Admin.QueryRow(ctx, q, main.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM code_nodes WHERE graph_id = $1`:         0,
		`SELECT count(*) FROM code_edges WHERE graph_id = $1`:         0,
		`SELECT count(*) FROM code_graph_layouts WHERE graph_id = $1`: 0,
		// Append-only history stays.
		`SELECT count(*) FROM code_graph_commits WHERE graph_id = $1`:                                                         1,
		`SELECT count(*) FROM audit_events WHERE action = 'code_graph.drop' AND outcome = 'success' AND target_id = $1::text`: 1,
	} {
		if n := count(q); n != want {
			t.Errorf("%s: %d, want %d", q, n, want)
		}
	}
	// Reading the dropped branch finds nothing.
	if _, _, err := f.graphs.FindNodes(ctx, f.owner, codegraph.GraphRef{Scope: scope, Repo: "payments-api", Ref: "main"},
		"Run", nil, "", 5); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("read dropped graph: %v", err)
	}

	// The client's next sync: its incremental ingest conflicts on an empty
	// head, so it sends a full extraction, which restores the graph.
	_, err = f.graphs.Ingest(ctx, f.writer, codegraph.IngestInput{Scope: scope, Repo: "payments-api", Ref: "main",
		Extractor: "codeboard/1", BaseCommit: c1, Commit: c2, Files: repoV1()[:1]})
	var conflict *codegraph.ConflictError
	if !errors.As(err, &conflict) || conflict.CurrentHead != "" {
		t.Fatalf("incremental ingest after drop: %v", err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: "main", Extractor: "codeboard/1",
		Commit: c2, Full: true, Files: repoV1()})
	if g := graphOf("main"); g.HeadCommit != c2 || g.ID != main.ID {
		t.Fatalf("graph not restored: %+v", g)
	}

	// Every branch at once.
	res, err = f.graphs.DropGraphs(ctx, maintainer, scope, "payments-api", "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Refs, []string{"feature", "main"}) || res.NodesDeleted != 14 {
		t.Fatalf("drop all: %+v", res)
	}
	if gs, err := f.graphs.ListGraphs(ctx, f.owner, scope); err != nil || len(gs) != 0 {
		t.Fatalf("graphs left: %v %v", gs, err)
	}
	if _, err := f.graphs.DropGraphs(ctx, maintainer, scope, "payments-api", ""); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("second drop: got %v, want not found", err)
	}
}
