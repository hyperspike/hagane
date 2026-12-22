package security

import (
	"context"
	"crypto/sha256"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
)

// publicGraph is a dependency version's graph in the reference tier,
// written as codeboard_reference.
type publicGraph struct {
	tier  reference.Tier
	graph uuid.UUID
	nodes map[string]uuid.UUID
}

func (w *world) newPublicGraph() publicGraph {
	w.t.Helper()
	ctx := context.Background()
	tier, created, err := reference.InitTier(ctx, w.db.Operator, "public-deps", "Public dependencies")
	if err != nil || !created {
		w.t.Fatalf("init the reference tier: created %v, %v", created, err)
	}
	g := publicGraph{tier: tier, nodes: map[string]uuid.UUID{}}
	err = w.asReference(func(tx pgx.Tx) error {
		var repo uuid.UUID
		if err := tx.QueryRow(ctx, `INSERT INTO code_repos (org_id, scope_id, name, created_by) VALUES ($1, $1, 'go:github.com/spf13/cobra', $2) RETURNING id`,
			tier.OrgID, tier.PrincipalID).Scan(&repo); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO code_graphs (org_id, scope_id, repo_id, ref, created_by) VALUES ($1, $1, $2, 'v1.8.1', $3) RETURNING id`,
			tier.OrgID, repo, tier.PrincipalID).Scan(&g.graph); err != nil {
			return err
		}
		for _, k := range []string{".::Command", ".::Command.Execute"} {
			id, err := insertCodeNode(tx, tier.OrgID, tier.OrgID, g.graph, k)
			if err != nil {
				return err
			}
			g.nodes[k] = id
		}
		if err := insertCodeEdge(tx, tier.OrgID, tier.OrgID, g.graph, g.nodes[".::Command.Execute"], g.nodes[".::Command"]); err != nil {
			return err
		}
		content := []byte("package cobra\n")
		sum := sha256.Sum256(content)
		_, err := tx.Exec(ctx, `INSERT INTO code_blobs (scope_id, org_id, sha256, content, created_by) VALUES ($1, $1, $2, $3, $4)`,
			tier.OrgID, sum[:], content, tier.PrincipalID)
		return err
	})
	if err != nil {
		w.t.Fatalf("write the public graph as codeboard_reference: %v", err)
	}
	return g
}

// asReference runs fn in a committed transaction as codeboard_reference.
func (w *world) asReference(fn func(tx pgx.Tx) error) error {
	ctx := context.Background()
	tx, err := w.db.Reference.Begin(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TestReferenceTierBoundaries: the public reference tier (migration 00030)
// is read by every authenticated principal and written only by
// codeboard_reference, which in turn reads no tenant data beyond which
// dependency symbols tenants use, and resolves those uses only into the
// tier.
func TestReferenceTierBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	pub := w.newPublicGraph()
	tenant := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b")
	if err := w.asAppCommit(w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, insertExternalRef, tenant.nodes["a"], tenant.graph, ".::Command.Execute")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := postgres.CheckRuntimeRole(ctx, w.db.Reference, postgres.RoleReference); err != nil {
		t.Fatalf("reference role: %v", err)
	}
	for name, pool := range map[string]*pgxpool.Pool{"app": w.db.App, "graph": w.db.Graph} {
		if err := postgres.CheckRuntimeRole(ctx, pool, postgres.RoleReference); err == nil {
			t.Errorf("%s role accepted as the reference role", name)
		}
	}

	// Reads: everyone authenticated, in any organization or none.
	for _, p := range []memory.Principal{w.billingWriter, w.globexOwner, w.nobody} {
		for table, want := range map[string]int{"code_repos": 1, "code_graphs": 1, "code_nodes": 2, "code_edges": 1, "code_blobs": 1} {
			got := w.count(p, `SELECT count(*) FROM `+table+` WHERE org_id = $1`, pub.tier.OrgID)
			if got != want {
				t.Errorf("%s sees %d public %s, want %d", p.DisplayName, got, table, want)
			}
		}
	}
	if got := w.count(w.globexOwner, `SELECT count(*) FROM code_nodes WHERE org_id <> $1`, pub.tier.OrgID); got != 0 {
		t.Errorf("globex sees %d of acme's nodes through the public tier's policies", got)
	}
	if got := w.count(memory.Principal{}, `SELECT count(*) FROM code_nodes`); got != 0 {
		t.Errorf("an unset principal sees %d nodes", got)
	}

	refused := func(what string, run func(func(pgx.Tx) error) error, stmt string, args ...any) {
		t.Helper()
		if err := run(func(tx pgx.Tx) error {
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
	asOwner := func(fn func(pgx.Tx) error) error { return w.asApp(w.owner, fn) }
	asRef := func(fn func(pgx.Tx) error) error { return w.asReference(fn) }
	asOperator := func(fn func(pgx.Tx) error) error {
		tx, err := w.db.Operator.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		return fn(tx)
	}

	// Tenants cannot write the tier.
	refused("a tenant inserting a node into a public graph", asBilling, `
INSERT INTO code_nodes (org_id, scope_id, graph_id, key, kind, name, file_path) VALUES ($1, $1, $2, 'x', 'function', 'x', 'x.go')`,
		pub.tier.OrgID, pub.graph)
	refused("a tenant renaming a public node", asBilling, `UPDATE code_nodes SET name = 'pwned' WHERE org_id = $1`, pub.tier.OrgID)
	refused("a tenant deleting public nodes", asOwner, `DELETE FROM code_nodes WHERE org_id = $1`, pub.tier.OrgID)
	refused("a tenant deleting public source", asOwner, `DELETE FROM code_blobs WHERE org_id = $1`, pub.tier.OrgID)
	refused("a tenant creating a public repository", asBilling, `
INSERT INTO code_repos (org_id, scope_id, name, created_by) VALUES ($1, $1, 'go:example.com/evil', cb_principal())`, pub.tier.OrgID)
	refused("a tenant naming its own repository like a dependency", asBilling, `
INSERT INTO code_repos (org_id, scope_id, name, created_by) VALUES ($1, $2, 'go:example.com/evil', cb_principal())`,
		w.scopes["acme"].OrgID, tenant.scope)
	refused("a tenant resolving its own reference", asBilling, `UPDATE code_external_refs SET resolved_node = $1, resolved_provenance = 'extracted'`,
		pub.nodes[".::Command.Execute"])

	// Edges never cross tiers.
	refused("a tenant edge into a public node", asBilling, `
INSERT INTO code_edges (org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path)
VALUES ($1, $2, $3, $4, $5, 'calls', 'extracted', 100, 'main.go')`,
		w.scopes["acme"].OrgID, tenant.scope, tenant.graph, tenant.nodes["a"], pub.nodes[".::Command"])
	refused("a public edge into a tenant node", asRef, `
INSERT INTO code_edges (org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path)
VALUES ($1, $1, $2, $3, $4, 'calls', 'extracted', 100, 'x.go')`,
		pub.tier.OrgID, pub.graph, pub.nodes[".::Command"], tenant.nodes["a"])

	// Nobody joins the tier: no members, no group mappings, no second tier,
	// and marking cannot be undone.
	if err := w.admin.AddMember(ctx, uuid.Nil, pub.tier.Path, w.billingWriter.ID, memory.RoleWriter, false); err == nil {
		t.Error("an operator made a tenant a member of the reference tier")
	}
	refused("a group mapping onto the tier", asOperator, `
INSERT INTO idp_group_mappings (org_id, issuer, group_name, scope_id, role) VALUES ($1, 'https://idp.example', 'everyone', $1, 'writer')`,
		pub.tier.OrgID)
	refused("unmarking the tier", asOperator, `DELETE FROM reference_tier`)
	refused("marking a tenant organization as a second tier", asOperator,
		`INSERT INTO reference_tier (org_id, principal_id) VALUES ($1, $2)`, w.scopes["globex"].OrgID, pub.tier.PrincipalID)
	if _, created, err := reference.InitTier(ctx, w.db.Operator, "other", "Other"); err != nil || created {
		t.Errorf("a second init: created %v, %v", created, err)
	}

	// The reference role sees no tenant rows. Which dependency versions
	// tenants use, and resolving those uses, go through fixed functions
	// (migration 00032).
	var n int
	for _, q := range []string{`SELECT count(*) FROM code_nodes WHERE org_id <> cb_reference_org()`,
		`SELECT count(*) FROM code_repos WHERE org_id <> cb_reference_org()`,
		`SELECT count(*) FROM scopes WHERE org_id <> cb_reference_org()`,
		`SELECT count(*) FROM code_external_refs WHERE org_id <> cb_reference_org()`} {
		if err := w.db.Reference.QueryRow(ctx, q).Scan(&n); err != nil || n != 0 {
			t.Errorf("reference role: %s = %d, %v", q, n, err)
		}
	}
	for _, q := range []string{`SELECT count(*) FROM memories`, `SELECT count(*) FROM scope_members`, `SELECT count(*) FROM principals`} {
		if _, err := w.db.Reference.Exec(ctx, q); err == nil {
			t.Errorf("reference role ran %s", q)
		}
	}
	// Wanted only from repositories that fetch dependencies (00047).
	var wanted string
	if err := w.db.Reference.QueryRow(ctx, `SELECT count(*)::text FROM cb_reference_wanted_go()`).Scan(&wanted); err != nil || wanted != "0" {
		t.Fatalf("reference role's wanted versions with fetching off: %q %v", wanted, err)
	}
	if _, err := w.db.Admin.Exec(ctx, `UPDATE code_repos SET fetch_dependencies = true WHERE org_id IS DISTINCT FROM cb_reference_org()`); err != nil {
		t.Fatal(err)
	}
	if err := w.db.Reference.QueryRow(ctx, `SELECT package || '@' || version || ' ' || array_to_string(dirs, ',') || ' ' || uses FROM cb_reference_wanted_go()`).Scan(&wanted); err != nil ||
		wanted != "github.com/spf13/cobra@v1.8.1 . 1" {
		t.Fatalf("reference role's wanted versions: %q %v", wanted, err)
	}
	for _, fn := range []string{`SELECT cb_reference_wanted_go()`, `SELECT * FROM cb_reference_wanted_go_via()`, `SELECT * FROM cb_reference_resolvable_go()`, `SELECT * FROM cb_reference_resolvable('npm')`, `SELECT cb_resolved_changes_through($1, 'calls', NULL, NULL)`, `SELECT cb_reference_resolve($1, 'go', 'm', 'v1')`, `SELECT cb_reference_mark('go', 'm', 'v1', true)`} {
		args := []any{}
		if strings.Contains(fn, "$1") {
			args = append(args, pub.graph)
		}
		for name, run := range map[string]func(func(pgx.Tx) error) error{"app": asBilling, "graph": func(fn func(pgx.Tx) error) error {
			tx, err := w.db.Graph.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			return fn(tx)
		}} {
			if err := run(func(tx pgx.Tx) error { _, err := tx.Exec(ctx, fn, args...); return err }); err == nil {
				t.Errorf("%s role ran %s", name, fn)
			}
		}
	}
	refused("the reference role writing a tenant graph", asRef, `
INSERT INTO code_nodes (org_id, scope_id, graph_id, key, kind, name, file_path) VALUES ($1, $2, $3, 'x', 'function', 'x', 'x.go')`,
		w.scopes["acme"].OrgID, tenant.scope, tenant.graph)
	refused("the reference role deleting tenant references", asRef, `DELETE FROM code_external_refs WHERE org_id <> cb_reference_org()`)
	refused("the reference role updating tenant references directly", asRef,
		`UPDATE code_external_refs SET resolved_node = $1, resolved_provenance = 'extracted'`, pub.nodes[".::Command.Execute"])
	refused("the reference role resolving into a tenant graph", asRef,
		`SELECT cb_reference_resolve($1, 'go', 'github.com/spf13/cobra', 'v1.8.1')`, tenant.graph)

	// Resolution into the tier works, the tenant sees it, and deleting the
	// public node makes the use unresolved again.
	var resolvedN int64
	if err := w.asReference(func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT cb_reference_resolve($1, 'go', 'github.com/spf13/cobra', 'v1.8.1')`, pub.graph).Scan(&resolvedN)
	}); err != nil || resolvedN != 1 {
		t.Fatalf("resolve: %d %v", resolvedN, err)
	}
	if got := w.count(w.billingWriter, `
SELECT count(*) FROM code_external_refs x JOIN code_nodes n ON n.id = x.resolved_node
WHERE n.key = '.::Command.Execute' AND x.resolved_provenance = 'extracted'`); got != 1 {
		t.Errorf("the tenant follows %d resolved references into the tier, want 1", got)
	}
	if got := w.count(w.globexOwner, `SELECT count(*) FROM code_external_refs`); got != 0 {
		t.Errorf("globex sees %d of acme's references once resolved", got)
	}
	if err := w.asReference(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM code_nodes WHERE id = $1`, pub.nodes[".::Command.Execute"])
		return err
	}); err != nil {
		t.Fatalf("reference role deletes its node: %v", err)
	}
	var prov *string
	if err := w.db.Admin.QueryRow(ctx, `SELECT resolved_provenance FROM code_external_refs WHERE resolved_node IS NULL`).Scan(&prov); err != nil || prov != nil {
		t.Errorf("after the resolved node went: provenance %v, %v", prov, err)
	}

	// The other runtime roles cannot write the tier either.
	for name, pool := range map[string]*pgxpool.Pool{"worker": w.db.Worker, "mirror": w.db.Mirror, "graph": w.db.Graph} {
		if _, err := pool.Exec(ctx, `DELETE FROM code_blobs`); err == nil {
			t.Errorf("%s role deletes source", name)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO reference_tier (org_id, principal_id) SELECT org_id, principal_id FROM reference_tier`); err == nil ||
			!strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s role writes reference_tier: %v", name, err)
		}
	}
}
