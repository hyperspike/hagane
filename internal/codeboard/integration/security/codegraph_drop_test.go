package security

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// TestCodeGraphDropLayoutBoundaries: the app role deletes a stored layout
// only through cb_drop_code_graph_layout (migration 00033), and only for a
// graph that has been emptied, in a scope where it is a writer. The layout
// otherwise stays the graph worker's (TestCodeGraphLayoutBoundaries).
func TestCodeGraphDropLayoutBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	g := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b")
	const head = "1111111111111111111111111111111111111111"
	if _, err := w.db.Admin.Exec(ctx, `UPDATE code_graphs SET head_commit = $1 WHERE id = $2`, head, g.graph); err != nil {
		t.Fatal(err)
	}
	if n, err := db.New(w.db.Graph).UpsertCodeGraphLayout(ctx, db.UpsertCodeGraphLayoutParams{
		NodeIds: []uuid.UUID{g.nodes["a"], g.nodes["b"]}, Xs: []float32{1, 2}, Ys: []float32{3, 4}, GraphID: g.graph}); err != nil || n != 1 {
		t.Fatalf("graph role stores a layout: %d %v", n, err)
	}
	drop := func(p memory.Principal) int64 {
		t.Helper()
		var n int64
		if err := w.asAppCommit(p, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT cb_drop_code_graph_layout($1)`, g.graph).Scan(&n)
		}); err != nil {
			t.Fatalf("%s: %v", p.DisplayName, err)
		}
		return n
	}
	left := func() int {
		t.Helper()
		var c int
		if err := w.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_graph_layouts WHERE graph_id = $1`, g.graph).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}

	// The graph still has a head: nobody may drop its layout.
	if n := drop(w.billingWriter); n != 0 || left() != 1 {
		t.Fatalf("layout of a live graph dropped (%d)", n)
	}
	if _, err := w.db.Admin.Exec(ctx, `UPDATE code_graphs SET head_commit = NULL WHERE id = $1`, g.graph); err != nil {
		t.Fatal(err)
	}
	// Emptied, but the caller is not a writer on the graph's own scope.
	for name, p := range map[string]memory.Principal{
		"sibling project writer": w.paymentsWriter,
		"other tenant":           w.globexOwner,
		"team reader":            w.teamReader,
		"no grants":              w.nobody,
	} {
		if n := drop(p); n != 0 || left() != 1 {
			t.Errorf("%s dropped the layout (%d)", name, n)
		}
	}
	if n := drop(w.billingWriter); n != 1 || left() != 0 {
		t.Fatalf("writer on an emptied graph: dropped %d, %d left", n, left())
	}
	// Other roles may not call it at all.
	if _, err := w.db.Graph.Exec(ctx, `SELECT cb_drop_code_graph_layout($1)`, g.graph); err == nil {
		t.Error("graph role may call cb_drop_code_graph_layout")
	}
	if _, err := w.db.Worker.Exec(ctx, `SELECT cb_drop_code_graph_layout($1)`, g.graph); err == nil {
		t.Error("worker role may call cb_drop_code_graph_layout")
	}
}
