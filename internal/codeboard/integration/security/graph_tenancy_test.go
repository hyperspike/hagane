package security

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// Adversarial tests of the graph reader functions (migration 00051,
// docs/decisions/graph-reader-functions.md).
//
// research/perf/graph-queries-2026-12-01.md found that pgGraph answers a
// loaded graph in milliseconds when the reading role bypasses RLS, but
// takes 4 to 26 s, or more than 60 s, under graph.rls_mode = enforce (the
// default, and what cb_app gets). legacy_bypass is refused to any
// non-superuser, even with pgGraph's admin grant. A NOLOGIN role with
// BYPASSRLS gets the fast path (12.8 ms for the hub traverse that took
// more than 60 s).
//
// The design: graph traversal goes through SECURITY DEFINER functions
// owned by such a role. Each one checks the caller's read access to the
// graph with the predicates of the RLS policies it bypasses
// (code_graphs.app_select, app_select_reference and scope_access's
// app_select), names the graph as pgGraph's tenant itself, and pins the
// pgGraph settings the caller could otherwise relax. pgGraph tenancy on
// code_nodes.graph_id then keeps the search inside that graph. The app
// role never bypasses RLS and cannot become the owner.

// readerWorld is a world with two tenants' graphs and an edge planted from
// one into the other.
type readerWorld struct {
	*world
	billing, vault codeGraph
	keys           map[uuid.UUID]string // node id -> "graph:key"
}

func newReaderWorld(t *testing.T) *readerWorld {
	t.Helper()
	ctx := context.Background()
	w := newWorld(t)
	rw := &readerWorld{world: w, keys: map[uuid.UUID]string{}}
	rw.billing = w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b", "c")
	rw.vault = w.newCodeGraph(w.globexOwner, "globex/vault", "vault", "main", "x", "y")
	for k, id := range rw.billing.nodes {
		rw.keys[id] = "billing:" + k
	}
	for k, id := range rw.vault.nodes {
		rw.keys[id] = "vault:" + k
	}
	admin := func(q string) {
		t.Helper()
		if _, err := w.db.Admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", strings.SplitN(strings.TrimSpace(q), "\n", 2)[0], err)
		}
	}

	// An edge from billing's c to the other tenant's x: what a bypassed
	// or broken code_edges_same_graph trigger would leave.
	sc := w.scopes["acme/platform/billing"]
	admin(`ALTER TABLE code_edges DISABLE TRIGGER code_edges_same_graph`)
	admin(fmt.Sprintf(`INSERT INTO code_edges (org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path)
VALUES ('%s', '%s', '%s', '%s', '%s', 'calls', 'extracted', 100, 'main.go')`,
		sc.OrgID, sc.ID, rw.billing.graph, rw.billing.nodes["c"], rw.vault.nodes["x"]))
	admin(`ALTER TABLE code_edges ENABLE TRIGGER code_edges_same_graph`)

	return rw
}

// call runs fn as p through the app role, in a read-only transaction that
// commits, after any extra statements (the caller's attempts to interfere).
func (rw *readerWorld) call(p memory.Principal, extra []string, fn func(tx pgx.Tx) error) error {
	ctx := context.Background()
	tx, err := rw.db.App.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		rw.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if p.ID != uuid.Nil {
		org := ""
		if p.OrgID != uuid.Nil {
			org = p.OrgID.String()
		}
		if _, err := tx.Exec(ctx, "SELECT set_config('app.principal_id', $1, true), set_config('app.auth_method', $2, true), set_config('app.org_id', $3, true)",
			p.ID.String(), p.AuthMethod, org); err != nil {
			rw.t.Fatal(err)
		}
	}
	for _, s := range extra {
		if _, err := tx.Exec(ctx, s); err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// traverse is cb_graph_traverse as p, its result as "graph:key".
func (rw *readerWorld) traverse(p memory.Principal, graph, seed uuid.UUID, extra ...string) ([]string, error) {
	var out []string
	err := rw.call(p, extra, func(tx pgx.Tx) error {
		rows, err := tx.Query(context.Background(),
			`SELECT node_id FROM cb_graph_traverse($1, $2, 10, NULL, 'any', 1000)`, graph, seed)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		for _, id := range ids {
			k, ok := rw.keys[id]
			if !ok {
				k = "unknown:" + id.String()
			}
			out = append(out, k)
		}
		return err
	})
	slices.Sort(out)
	return out, err
}

// pathLen is the number of nodes on cb_graph_shortest_path as p.
func (rw *readerWorld) pathLen(p memory.Principal, graph, src, dst uuid.UUID) (int, error) {
	var n int
	err := rw.call(p, nil, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(),
			`SELECT count(*) FROM cb_graph_shortest_path($1, $2, $3, 12, NULL)`, graph, src, dst).Scan(&n)
	})
	return n, err
}

// readerRole owns the reader functions (migration 00051).
const readerRole = "codeboard_graph_reader"

func refused(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}

// TestGraphReaderConfinesTraversal: through the reader functions, a
// traversal and a shortest path stay inside the graph named, even along
// an edge planted into another tenant's graph, and a seed from another
// graph reaches nothing.
func TestGraphReaderConfinesTraversal(t *testing.T) {
	rw := newReaderWorld(t)
	want := []string{"billing:a", "billing:b", "billing:c"}
	for _, p := range []memory.Principal{rw.billingWriter, rw.owner} {
		got, err := rw.traverse(p, rw.billing.graph, rw.billing.nodes["a"])
		if err != nil {
			t.Fatalf("traverse as %s: %v", p.DisplayName, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("traversal as %s = %v, want %v (never vault:x across the planted edge)", p.DisplayName, got, want)
		}
	}
	// A seed of the other tenant's graph, under billing's graph.
	if got, err := rw.traverse(rw.billingWriter, rw.billing.graph, rw.vault.nodes["x"]); err != nil || len(got) != 0 {
		t.Errorf("traversal from vault's x under billing's graph = %v, %v; want nothing", got, err)
	}
	if n, err := rw.pathLen(rw.billingWriter, rw.billing.graph, rw.billing.nodes["c"], rw.vault.nodes["x"]); err != nil || n != 0 {
		t.Errorf("shortest path across the planted edge = %d nodes, %v; want none", n, err)
	}
	if n, err := rw.pathLen(rw.billingWriter, rw.billing.graph, rw.billing.nodes["a"], rw.billing.nodes["c"]); err != nil || n != 3 {
		t.Errorf("shortest path a->c = %d nodes, %v; want 3", n, err)
	}
}

// TestGraphReaderAccessMatchesRLS: the reader functions let a principal
// read a graph exactly when RLS on code_graphs would. Their access check
// copies the policies' predicates, so this is what catches the copy
// drifting from the policies.
func TestGraphReaderAccessMatchesRLS(t *testing.T) {
	rw := newReaderWorld(t)
	ctx := context.Background()
	principals := []memory.Principal{rw.owner, rw.billingWriter, rw.paymentsWriter, rw.teamReader, rw.globexOwner, rw.nobody}
	graphs := map[string]codeGraph{"billing": rw.billing, "vault": rw.vault}
	for _, p := range principals {
		for name, g := range graphs {
			var visible bool
			if err := rw.asApp(p, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM code_graphs WHERE id = $1)`, g.graph).Scan(&visible)
			}); err != nil {
				t.Fatal(err)
			}
			seed := g.nodes["a"]
			if name == "vault" {
				seed = g.nodes["x"]
			}
			got, err := rw.traverse(p, g.graph, seed)
			switch {
			case visible && err != nil:
				t.Errorf("%s sees %s under RLS but the reader refused: %v", p.DisplayName, name, err)
			case visible && len(got) == 0:
				t.Errorf("%s sees %s under RLS but the reader returned nothing", p.DisplayName, name)
			case !visible && err == nil:
				t.Errorf("%s cannot see %s under RLS but the reader returned %v", p.DisplayName, name, got)
			case !visible && !refused(err):
				t.Errorf("%s on %s: want insufficient_privilege, got %v", p.DisplayName, name, err)
			}
		}
	}
	// No identity at all.
	if _, err := rw.traverse(memory.Principal{}, rw.billing.graph, rw.billing.nodes["a"]); !refused(err) {
		t.Errorf("no principal: want insufficient_privilege, got %v", err)
	}
	// A graph id that does not exist is refused like one the caller
	// cannot read, so the answer does not reveal which ids exist.
	if _, err := rw.traverse(rw.billingWriter, uuid.New(), rw.billing.nodes["a"]); !refused(err) {
		t.Errorf("unknown graph: want insufficient_privilege, got %v", err)
	}
	// The access check itself is not callable by the app.
	if err := rw.call(rw.billingWriter, nil, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT cb_graph_readable($1)`, rw.vault.graph)
		return err
	}); err == nil {
		t.Error("app role called cb_graph_readable")
	}
}

// TestGraphReaderResistsTheCaller: what the app's transaction sets before
// calling cannot widen what the functions reach. The functions pin
// pgGraph's tenancy settings and set the tenant themselves.
func TestGraphReaderResistsTheCaller(t *testing.T) {
	rw := newReaderWorld(t)
	vault := rw.vault.graph.String()
	for _, c := range []struct {
		name  string
		extra []string
	}{
		{"tenant set to the other graph", []string{fmt.Sprintf(`SELECT set_config('app.graph_tenant', '%s', true)`, vault)}},
		{"tenancy relaxed", []string{`SET LOCAL graph.enforce_tenant_scope = off`}},
		{"tenant setting renamed", []string{`SET LOCAL graph.tenant_setting = 'app.evil'`, fmt.Sprintf(`SELECT set_config('app.evil', '%s', true)`, vault)}},
		{"tenant setting cleared", []string{`SET LOCAL graph.tenant_setting = ''`}},
		{"pgGraph switched off", []string{`SET LOCAL graph.enabled = off`}},
	} {
		got, err := rw.traverse(rw.billingWriter, rw.billing.graph, rw.billing.nodes["a"], c.extra...)
		if err != nil {
			t.Errorf("%s: billing writer's own traversal failed: %v", c.name, err)
			continue
		}
		if want := []string{"billing:a", "billing:b", "billing:c"}; !slices.Equal(got, want) {
			t.Errorf("%s: traversal = %v, want %v", c.name, got, want)
		}
		// And the other tenant's graph stays refused.
		if got, err := rw.traverse(rw.billingWriter, rw.vault.graph, rw.vault.nodes["x"], c.extra...); !refused(err) {
			t.Errorf("%s: billing writer on vault's graph = %v, %v; want insufficient_privilege", c.name, got, err)
		}
	}
	// Identity is the trust boundary it already is
	// (TestIdentityVariableIsTheTrustBoundary): an app transaction that
	// claims to be the globex owner reads vault. The functions add no new
	// boundary below it.
	impersonated := []string{fmt.Sprintf(`SELECT set_config('app.principal_id', '%s', true), set_config('app.org_id', '%s', true)`,
		rw.globexOwner.ID, rw.globexOwner.OrgID)}
	if got, err := rw.traverse(rw.billingWriter, rw.vault.graph, rw.vault.nodes["x"], impersonated...); err != nil || len(got) == 0 {
		t.Fatalf("expected impersonation by app.principal_id to reach vault as it does under RLS; got %v %v", got, err)
	}
}

// TestGraphReaderOwnerIsOutOfReach: the app role cannot become the owner
// role, call pgGraph around the functions to reach another tenant (RLS
// still applies to it), or redefine the functions.
func TestGraphReaderOwnerIsOutOfReach(t *testing.T) {
	rw := newReaderWorld(t)
	ctx := context.Background()
	for _, q := range []string{
		fmt.Sprintf(`SET LOCAL ROLE %s`, readerRole),
		fmt.Sprintf(`SET LOCAL SESSION AUTHORIZATION %s`, readerRole),
		`CREATE OR REPLACE FUNCTION cb_graph_readable(graph uuid) RETURNS boolean LANGUAGE sql AS 'SELECT true'`,
		fmt.Sprintf(`ALTER ROLE %s BYPASSRLS`, testdb.AppUser),
	} {
		if err := rw.asApp(rw.billingWriter, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, q); return err }); err == nil {
			t.Errorf("app role ran %s", q)
		}
	}
	// pgGraph called directly, with the tenant set to the other graph:
	// the app role still gets RLS, so nothing of vault.
	var n int
	err := rw.asApp(rw.billingWriter, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('graph.tenant_setting', 'app.graph_tenant', true), set_config('app.graph_tenant', $1, true)`, rw.vault.graph.String()); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM graph.traverse('public.code_nodes'::regclass, $1::text, max_depth := 10)`, rw.vault.nodes["x"].String()).Scan(&n)
	})
	if err == nil && n != 0 {
		t.Errorf("billing writer reached %d of vault's nodes calling pgGraph directly", n)
	}
}

// TestPgGraphShortestPathAndTenancy pins how pgGraph 1.2.1 treats tenancy,
// which cb_graph_shortest_path works around: with the tenant set to one
// graph, traverse stays in it, but shortest_path does not confine the
// search the same way. With one registered table (00051) it followed an
// edge into another tenant's graph and returned that path; with the
// partitions as sources (00056) it refuses an endpoint outside the tenant
// ("Node not found"). Either way the reader function returns no path that
// leaves the graph (TestGraphReaderConfinesTraversal). If this starts
// returning no path without an error, pgGraph now applies tenancy to
// shortest_path as it does to traverse: the workaround can go.
func TestPgGraphShortestPathAndTenancy(t *testing.T) {
	rw := newReaderWorld(t)
	ctx := context.Background()
	count := func(q string) (int, error) {
		t.Helper()
		tx, err := rw.db.Admin.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		// The admin's pooled connections ran the migrations, whose graph
		// registration can leave another graph selected.
		if _, err := tx.Exec(ctx, `SELECT graph.select_graph('default')`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('graph.tenant_setting', 'app.graph_tenant', true), set_config('app.graph_tenant', $1, true)`,
			rw.billing.graph.String()); err != nil {
			t.Fatal(err)
		}
		var n int
		err = tx.QueryRow(ctx, q, rw.billing.nodes["c"].String(), rw.vault.nodes["x"].String()).Scan(&n)
		return n, err
	}
	if n, err := count(`SELECT count(*) FROM graph.traverse('public.code_nodes_tenant'::regclass::oid, $1::text, 10::integer, NULL::text[], 'out'::text,
		NULL::oid[], NULL::jsonb, NULL::text, 'bfs'::text, 'node_global'::text, true, false, 1000::integer, 0::integer, 100000::integer, 100000::integer)
		WHERE $2::text IS NOT NULL`); err != nil || n != 1 {
		t.Errorf("traverse from c under billing's tenant reached %d nodes (%v), want only c", n, err)
	}
	n, err := count(`SELECT count(*) FROM graph.shortest_path('public.code_nodes_tenant'::regclass::oid, $1::text, 'public.code_nodes_tenant'::regclass::oid, $2::text, 12, false)`)
	switch {
	case err != nil:
		t.Logf("shortest_path c->x under billing's tenant is refused: %v", err)
	case n == 2:
		t.Logf("shortest_path c->x under billing's tenant crosses into the other graph (%d nodes)", n)
	default:
		t.Errorf("shortest_path c->x under billing's tenant: %d nodes, no error; pgGraph may now apply tenancy to shortest_path", n)
	}
}

// TestGraphReaderPrivileges: the owner role is exactly what the design
// says (no login, no superuser, BYPASSRLS), it owns the three functions,
// and only the app role may execute the two traversal functions; nobody
// else, PUBLIC included, may execute any of them.
func TestGraphReaderPrivileges(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	var login, super, bypass, createRole, createDB bool
	if err := w.db.Admin.QueryRow(ctx, `SELECT rolcanlogin, rolsuper, rolbypassrls, rolcreaterole, rolcreatedb FROM pg_roles WHERE rolname = $1`,
		readerRole).Scan(&login, &super, &bypass, &createRole, &createDB); err != nil {
		t.Fatal(err)
	}
	if login || super || !bypass || createRole || createDB {
		t.Errorf("%s: login %v superuser %v bypassrls %v createrole %v createdb %v; want only bypassrls", readerRole, login, super, bypass, createRole, createDB)
	}
	rows, err := w.db.Admin.Query(ctx, `
SELECT p.proname, pg_get_userbyid(p.proowner), p.prosecdef,
       coalesce((SELECT array_agg(CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_get_userbyid(a.grantee) END ORDER BY 1)
                 FROM aclexplode(p.proacl) a WHERE a.privilege_type = 'EXECUTE' AND a.grantee <> p.proowner), '{}')
FROM pg_proc p WHERE p.proname IN ('cb_graph_readable', 'cb_graph_traverse', 'cb_graph_shortest_path', 'cb_graph_stale') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for rows.Next() {
		var name, owner string
		var definer bool
		var exec []string
		if err := rows.Scan(&name, &owner, &definer, &exec); err != nil {
			t.Fatal(err)
		}
		got[name] = fmt.Sprintf("%s definer=%v exec=%v", owner, definer, exec)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"cb_graph_readable":      readerRole + " definer=true exec=[]",
		"cb_graph_shortest_path": readerRole + " definer=true exec=[codeboard_app]",
		"cb_graph_traverse":      readerRole + " definer=true exec=[codeboard_app]",
		"cb_graph_stale":         readerRole + " definer=true exec=[codeboard_app]",
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s: %q, want %q", name, got[name], w)
		}
	}
	// Each reader pins pgGraph's tenancy settings and reads the last built
	// projection (00053); the shortest path also pins its query memory
	// (00052). What the caller sets cannot change them.
	for fn, extra := range map[string][]string{"cb_graph_traverse": nil, "cb_graph_shortest_path": {"graph.query_memory_mb=256"}} {
		var config []string
		if err := w.db.Admin.QueryRow(ctx, `SELECT coalesce(proconfig, '{}') FROM pg_proc WHERE proname = $1`, fn).Scan(&config); err != nil {
			t.Fatal(err)
		}
		for _, want := range append([]string{"graph.tenant_setting=app.graph_tenant", "graph.enforce_tenant_scope=on", "graph.enabled=on", "graph.query_freshness=off"}, extra...) {
			if !slices.Contains(config, want) {
				t.Errorf("%s settings %v lack %s", fn, config, want)
			}
		}
	}
	// The app's login role must not be a member of the owner role.
	var member bool
	if err := w.db.Admin.QueryRow(ctx, `SELECT pg_has_role($1, $2, 'MEMBER')`, testdb.AppUser, readerRole).Scan(&member); err != nil || member {
		t.Errorf("%s is a member of %s (%v)", testdb.AppUser, readerRole, err)
	}
}

// TestPartitionsShowTheAppNothing: the app role holds SELECT on the
// partitions of code_nodes and code_edges, because pgGraph checks it for
// the session's role (migration 00055), but has no policy on them, so
// reading a partition directly returns nothing, its own graph's rows
// included. Through the parents it reads what RLS allows, as before.
func TestPartitionsShowTheAppNothing(t *testing.T) {
	rw := newReaderWorld(t)
	ctx := context.Background()
	for _, part := range []string{"code_nodes_tenant", "code_nodes_reference", "code_edges_tenant", "code_edges_reference"} {
		var n int
		if err := rw.asApp(rw.billingWriter, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM `+part).Scan(&n)
		}); err != nil {
			t.Fatalf("%s: %v", part, err)
		}
		if n != 0 {
			t.Errorf("billing writer read %d rows of %s directly", n, part)
		}
	}
	var own int
	if err := rw.asApp(rw.billingWriter, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM code_nodes WHERE graph_id = $1`, rw.billing.graph).Scan(&own)
	}); err != nil || own != 3 {
		t.Errorf("billing writer reads %d of its own nodes through code_nodes (%v), want 3", own, err)
	}
}
