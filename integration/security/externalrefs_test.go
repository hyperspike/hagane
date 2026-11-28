package security

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// errNoRows marks a statement RLS let through without touching a row.
var errNoRows = errors.New("no rows affected")

const insertExternalRef = `
INSERT INTO code_external_refs (org_id, scope_id, graph_id, src, kind, ecosystem, package, version, target_key, origin_path, line)
SELECT n.org_id, n.scope_id, $2, n.id, 'calls', 'go', 'github.com/spf13/cobra', 'v1.8.1', $3, 'main.go', 3
FROM code_nodes n WHERE n.id = $1`

// TestCodeExternalRefsBoundaries: external references (migration 00028)
// follow the graph's scope like edges, stay inside their graph, and their
// resolution columns are closed to the app role, so a tenant cannot point
// a use at another graph's node.
func TestCodeExternalRefsBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	billing := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b")
	payments := w.newCodeGraph(w.paymentsWriter, "acme/platform/payments", "pay-svc", "main", "p")
	platform := w.newCodeGraph(w.owner, "acme/platform", "platform-svc", "main", "q")

	insert := func(as string, tx pgx.Tx, src, graph uuid.UUID, target string) error {
		tag, err := tx.Exec(ctx, insertExternalRef, src, graph, target)
		if err == nil && tag.RowsAffected() != 1 {
			t.Fatalf("%s: insert from %s wrote %d rows (source node not visible?)", as, src, tag.RowsAffected())
		}
		return err
	}
	for _, c := range []struct {
		p     string
		g     codeGraph
		key   string
		write func(func(pgx.Tx) error) error
	}{
		{"billing writer", billing, "a", func(fn func(pgx.Tx) error) error { return w.asAppCommit(w.billingWriter, fn) }},
		{"payments writer", payments, "p", func(fn func(pgx.Tx) error) error { return w.asAppCommit(w.paymentsWriter, fn) }},
		{"owner", platform, "q", func(fn func(pgx.Tx) error) error { return w.asAppCommit(w.owner, fn) }},
	} {
		if err := c.write(func(tx pgx.Tx) error { return insert(c.p, tx, c.g.nodes[c.key], c.g.graph, ".::Execute") }); err != nil {
			t.Fatalf("%s writes an external reference in its own graph: %v", c.p, err)
		}
	}

	// Reading follows the graph: own scope and ancestors, nothing else.
	for _, c := range []struct {
		name string
		p    func() int
		want int
	}{
		{"billing writer (own + inherited platform)", func() int { return w.count(w.billingWriter, `SELECT count(*) FROM code_external_refs`) }, 2},
		{"payments reader (own + inherited platform)", func() int { return w.count(w.paymentsReader, `SELECT count(*) FROM code_external_refs`) }, 2},
		{"team reader (platform only)", func() int { return w.count(w.teamReader, `SELECT count(*) FROM code_external_refs`) }, 1},
		{"globex owner", func() int { return w.count(w.globexOwner, `SELECT count(*) FROM code_external_refs`) }, 0},
		{"nobody", func() int { return w.count(w.nobody, `SELECT count(*) FROM code_external_refs`) }, 0},
	} {
		if got := c.p(); got != c.want {
			t.Errorf("%s sees %d external references, want %d", c.name, got, c.want)
		}
	}

	refused := func(what string, p func(func(pgx.Tx) error) error, stmt string, args ...any) {
		t.Helper()
		if err := p(func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, stmt, args...)
			if err == nil && tag.RowsAffected() == 0 {
				return errNoRows
			}
			return err
		}); err == nil {
			t.Errorf("%s accepted", what)
		} else {
			t.Logf("%s: %v", what, err)
		}
	}
	asBilling := func(fn func(pgx.Tx) error) error { return w.asApp(w.billingWriter, fn) }
	asPaymentsReader := func(fn func(pgx.Tx) error) error { return w.asApp(w.paymentsReader, fn) }

	// Writing into another scope's graph, inherited or not.
	// With every id given, not read through RLS: the insert policy refuses.
	refused("billing writer inserting into payments' graph", asBilling, `
INSERT INTO code_external_refs (org_id, scope_id, graph_id, src, kind, ecosystem, package, target_key, origin_path)
VALUES ($1, $2, $3, $4, 'calls', 'go', 'm', '.::X', 'main.go')`,
		w.scopes["acme"].OrgID, payments.scope, payments.graph, payments.nodes["p"])
	refused("billing writer inserting into the inherited platform graph", asBilling, insertExternalRef, platform.nodes["q"], platform.graph, ".::X")
	refused("payments reader inserting", asPaymentsReader, insertExternalRef, payments.nodes["p"], payments.graph, ".::X")
	// A source node from another graph, under the writer's own graph id:
	// the trigger refuses it whatever RLS shows (the platform node is
	// visible to billing as inherited).
	refused("billing writer using platform's node as a source", asBilling, `
INSERT INTO code_external_refs (org_id, scope_id, graph_id, src, kind, ecosystem, package, target_key, origin_path)
SELECT $3::uuid, $4::uuid, $2, $1, 'calls', 'go', 'm', '.::X', 'main.go'`,
		platform.nodes["q"], billing.graph, w.scopes["acme"].OrgID, billing.scope)
	// Resolution is the reference worker's: no insert with it, no update.
	refused("billing writer inserting a resolved reference", asBilling, `
INSERT INTO code_external_refs (org_id, scope_id, graph_id, src, kind, ecosystem, package, target_key, origin_path, resolved_node, resolved_provenance)
SELECT n.org_id, n.scope_id, n.graph_id, n.id, 'calls', 'go', 'm', '.::Y', 'main.go', $2, 'extracted'
FROM code_nodes n WHERE n.id = $1`, billing.nodes["a"], payments.nodes["p"])
	refused("billing writer resolving a reference", asBilling,
		`UPDATE code_external_refs SET resolved_node = $1, resolved_provenance = 'extracted'`, payments.nodes["p"])
	refused("billing writer moving a reference to another source", asBilling,
		`UPDATE code_external_refs SET src = $1`, billing.nodes["b"])
	// Deletes reach only writable scopes.
	refused("billing writer deleting platform's references", asBilling,
		`DELETE FROM code_external_refs WHERE graph_id = $1`, platform.graph)
	refused("payments reader deleting", asPaymentsReader,
		`DELETE FROM code_external_refs WHERE graph_id = $1`, payments.graph)

	// The other runtime roles see nothing of them.
	// (The graph worker reads them for through edges, migration 00034.)
	for name, pool := range map[string]*pgxpool.Pool{"worker": w.db.Worker, "mirror": w.db.Mirror} {
		if _, err := pool.Exec(ctx, `SELECT count(*) FROM code_external_refs`); err == nil {
			t.Errorf("%s role reads code_external_refs", name)
		}
	}

	// Rows go with their source node.
	if _, err := w.db.Admin.Exec(ctx, `DELETE FROM code_nodes WHERE id = $1`, billing.nodes["a"]); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := w.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_external_refs WHERE graph_id = $1`, billing.graph).Scan(&left); err != nil || left != 0 {
		t.Errorf("references left after their source node was deleted: %d, %v", left, err)
	}
}

// TestCodeCallbackBoundaries: bindings stay in their graph, only the graph
// worker writes through edges, and only those, and their vias point into
// the reference tier (migration 00034).
func TestCodeCallbackBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	pub := w.newPublicGraph()
	billing := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b")
	payments := w.newCodeGraph(w.paymentsWriter, "acme/platform/payments", "pay-svc", "main", "p")
	asBilling := func(fn func(pgx.Tx) error) error { return w.asApp(w.billingWriter, fn) }
	bind := `
INSERT INTO code_external_refs (org_id, scope_id, graph_id, src, kind, ecosystem, package, version, target_key, origin_path, bound_node)
SELECT n.org_id, n.scope_id, n.graph_id, n.id, 'binds', 'go', 'github.com/spf13/cobra', 'v1.8.1', '.::Command.RunE', 'main.go', $2
FROM code_nodes n WHERE n.id = $1`
	if err := w.asAppCommit(w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, bind, billing.nodes["a"], billing.nodes["b"])
		return err
	}); err != nil {
		t.Fatalf("a binding within the graph: %v", err)
	}
	if err := asBilling(func(tx pgx.Tx) error { _, err := tx.Exec(ctx, bind, billing.nodes["a"], payments.nodes["p"]); return err }); err == nil {
		t.Error("a binding to another graph's node was accepted")
	}

	edge := `
INSERT INTO code_edges (org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path)
SELECT org_id, scope_id, graph_id, $1, $2, $3, $4, 50, $5 FROM code_nodes WHERE id = $1 RETURNING id`
	// Clients cannot write under the through origin.
	if err := asBilling(func(tx pgx.Tx) error {
		var id uuid.UUID
		return tx.QueryRow(ctx, edge, billing.nodes["b"], billing.nodes["a"], "calls", "inferred", ".codeboard/through").Scan(&id)
	}); err == nil {
		t.Error("the app wrote a through edge")
	}
	// The graph worker writes them, and nothing else.
	var through uuid.UUID
	if err := w.db.Graph.QueryRow(ctx, edge, billing.nodes["b"], billing.nodes["a"], "calls", "inferred", ".codeboard/through").Scan(&through); err != nil {
		t.Fatalf("graph role writes a through edge: %v", err)
	}
	for _, c := range [][3]string{{"calls", "extracted", ".codeboard/through"}, {"references", "inferred", ".codeboard/through"},
		{"calls", "inferred", "main.go"}} {
		var id uuid.UUID
		if err := w.db.Graph.QueryRow(ctx, edge, billing.nodes["a"], billing.nodes["b"], c[0], c[1], c[2]).Scan(&id); err == nil {
			t.Errorf("graph role wrote a %s %s edge from %s", c[1], c[0], c[2])
		}
	}
	// Edges still never cross graphs, through ones included.
	var cross uuid.UUID
	if err := w.db.Graph.QueryRow(ctx, edge, billing.nodes["a"], payments.nodes["p"], "calls", "inferred", ".codeboard/through").Scan(&cross); err == nil {
		t.Error("graph role wrote a through edge into another graph")
	}
	// Vias: a through edge, and a node of the tier.
	via := `INSERT INTO code_edge_vias (edge_id, org_id, scope_id, graph_id, via_node)
SELECT e.id, e.org_id, e.scope_id, e.graph_id, $2 FROM code_edges e WHERE e.id = $1`
	if _, err := w.db.Graph.Exec(ctx, via, through, billing.nodes["a"]); err == nil {
		t.Error("a via to a tenant node was accepted")
	}
	if _, err := w.db.Graph.Exec(ctx, via, through, pub.nodes[".::Command.Execute"]); err != nil {
		t.Fatalf("a via into the tier: %v", err)
	}
	var plain uuid.UUID
	if err := w.db.Admin.QueryRow(ctx, `SELECT id FROM code_edges WHERE graph_id = $1 AND origin_path = 'main.go' LIMIT 1`, billing.graph).Scan(&plain); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Graph.Exec(ctx, via, plain, pub.nodes[".::Command.Execute"]); err == nil {
		t.Error("a via on an extracted edge was accepted")
	}
	// The graph role deletes through edges only.
	if tag, err := w.db.Graph.Exec(ctx, `DELETE FROM code_edges WHERE graph_id = $1 AND kind = 'calls'`, billing.graph); err != nil || tag.RowsAffected() != 1 {
		t.Errorf("graph role's delete of calls edges: %d rows, %v (want only the through edge)", tag.RowsAffected(), err)
	}
	// Tenants read their vias; another organization does not.
	if n := w.count(w.globexOwner, `SELECT count(*) FROM code_edge_vias`); n != 0 {
		t.Errorf("globex sees %d vias", n)
	}
	// Callback summaries are the reference role's to write.
	summary := `INSERT INTO code_callback_summaries (org_id, scope_id, graph_id, func_node, slot_node)
SELECT org_id, scope_id, graph_id, $1, $2 FROM code_nodes WHERE id = $1`
	if err := asBilling(func(tx pgx.Tx) error { _, err := tx.Exec(ctx, summary, billing.nodes["a"], billing.nodes["b"]); return err }); err == nil {
		t.Error("the app wrote a callback summary")
	}
	if err := w.asReference(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, summary, pub.nodes[".::Command.Execute"], pub.nodes[".::Command"])
		return err
	}); err != nil {
		t.Fatalf("reference role writes a summary: %v", err)
	}
	if err := w.asReference(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO code_callback_summaries (org_id, scope_id, graph_id, func_node, slot_node) VALUES ($1, $2, $3, $4, $5)`,
			w.scopes["acme"].OrgID, billing.scope, billing.graph, billing.nodes["a"], billing.nodes["b"])
		return err
	}); err == nil {
		t.Error("the reference role wrote a tenant graph's summary")
	}
}
