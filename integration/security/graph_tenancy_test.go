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

	"vouchersecurity.com/codeboard/internal/memory"
	"vouchersecurity.com/codeboard/internal/testdb"
)

// These are the adversarial tests of a proposed design, not of code that
// exists yet: they set the design up in their own database and attack it.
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

// registerTenanted is migration 00011's registration with graph_id as the
// tenant column of code_nodes. Run one statement at a time: pgGraph
// refuses to build in the transaction that changed its registration.
var registerTenanted = []string{
	`DROP EXTENSION graph CASCADE`,
	`CREATE EXTENSION graph`,
	`SELECT graph.add_table(
    table_name    := 'public.code_nodes'::regclass,
    id_column     := 'id',
    columns       := ARRAY['name', 'qualified_name', 'kind', 'file_path'],
    tenant_column := 'graph_id')`,
	`SELECT graph.add_filter_column('public.code_nodes'::regclass, 'graph_id', 'uuid')`,
	`SELECT graph.add_filter_column('public.code_nodes'::regclass, 'kind', 'text')`,
	`SELECT graph.add_edge(
    from_table    := 'public.code_edges'::regclass,
    from_column   := 'src',
    to_table      := 'public.code_nodes'::regclass,
    to_column     := 'dst',
    label         := 'related',
    bidirectional := false,
    weight_column := 'confidence',
    label_column  := 'kind')`,
	`SELECT 1 FROM graph.build()`,
	`GRANT USAGE ON SCHEMA graph TO codeboard_app, codeboard_worker`,
	`GRANT SELECT ON graph._graphs, graph._sync_log, graph._sync_buffer TO codeboard_app, codeboard_worker`,
	`SELECT 1 FROM graph.grant_graph('default', 'codeboard_app', 'read')`,
	`SELECT 1 FROM graph.grant_graph('default', 'codeboard_worker', 'read')`,
}

// readerFunctions are the proposed functions; %[1]s is the owner role.
const readerFunctions = `
CREATE FUNCTION cb_graph_readable(graph uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT cb_principal() IS NOT NULL AND EXISTS (
        SELECT 1 FROM public.code_graphs g
        WHERE g.id = graph
          AND (g.scope_id IN (SELECT a.scope_id FROM public.scope_access a
                              WHERE a.principal_id = cb_principal() AND cb_org_ok(a.org_id))
               OR g.org_id = cb_reference_org()))
$$;

CREATE FUNCTION cb_graph_traverse(graph uuid, seed uuid, max_depth integer, edge_types text[], direction text, max_rows integer)
RETURNS TABLE (node_id uuid, depth integer, capped boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET graph.tenant_setting = 'app.graph_tenant'
SET graph.enforce_tenant_scope = on
SET graph.enabled = on
AS $$
BEGIN
    IF NOT cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    PERFORM set_config('app.graph_tenant', graph::text, true);
    RETURN QUERY
        SELECT t.node_id::uuid, t.depth, t.capped
        FROM graph.traverse('public.code_nodes'::regclass::oid, seed::text, max_depth, edge_types, direction,
                            NULL::oid[], NULL::jsonb, NULL::text, 'bfs'::text, 'node_global'::text,
                            true, false, max_rows, 0::integer, 100000::integer, 100000::integer) t
        JOIN public.code_nodes n ON n.id = t.node_id::uuid AND n.graph_id = graph;
END
$$;

CREATE FUNCTION cb_graph_shortest_path(graph uuid, src uuid, dst uuid, max_depth integer)
RETURNS TABLE (node_id uuid, edge_label text, step integer)
LANGUAGE plpgsql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET graph.tenant_setting = 'app.graph_tenant'
SET graph.enforce_tenant_scope = on
SET graph.enabled = on
AS $$
BEGIN
    IF NOT cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    PERFORM set_config('app.graph_tenant', graph::text, true);
    -- pgGraph 1.2.1 does not apply tenancy to shortest_path (unlike
    -- traverse), so a path that leaves the graph anywhere is no path.
    RETURN QUERY
        WITH p AS (
            SELECT sp.node_id::uuid AS node_id, coalesce(sp.edge_label, '') AS edge_label, sp.step::integer AS step
            FROM graph.shortest_path('public.code_nodes'::regclass::oid, src::text, 'public.code_nodes'::regclass::oid, dst::text,
                                     max_depth, false) sp)
        SELECT p.node_id, p.edge_label, p.step FROM p
        WHERE NOT EXISTS (SELECT 1 FROM p q LEFT JOIN public.code_nodes n ON n.id = q.node_id AND n.graph_id = graph
                          WHERE n.id IS NULL);
END
$$;

ALTER FUNCTION cb_graph_readable(uuid) OWNER TO %[1]s;
ALTER FUNCTION cb_graph_traverse(uuid, uuid, integer, text[], text, integer) OWNER TO %[1]s;
ALTER FUNCTION cb_graph_shortest_path(uuid, uuid, uuid, integer) OWNER TO %[1]s;
REVOKE EXECUTE ON FUNCTION cb_graph_readable(uuid), cb_graph_traverse(uuid, uuid, integer, text[], text, integer),
    cb_graph_shortest_path(uuid, uuid, uuid, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_graph_traverse(uuid, uuid, integer, text[], text, integer),
    cb_graph_shortest_path(uuid, uuid, uuid, integer) TO codeboard_app;`

// readerWorld is a world with two tenants' graphs, an edge planted from
// one into the other, a tenanted pgGraph registration and the reader
// functions.
type readerWorld struct {
	*world
	billing, vault codeGraph
	role           string               // the functions' owner role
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

	for _, q := range registerTenanted {
		admin(q)
	}

	// Roles are cluster-wide; this one is named after the test database
	// and dropped with it.
	rw.role = "cb_test_graph_reader_" + strings.TrimPrefix(w.db.Name, "codeboard_test_")
	rw.role = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			return r
		}
		return '_'
	}, strings.ToLower(rw.role))
	if len(rw.role) > 63 {
		rw.role = rw.role[:63]
	}
	admin(fmt.Sprintf(`CREATE ROLE %s NOLOGIN BYPASSRLS`, rw.role))
	t.Cleanup(func() {
		_, _ = w.db.Admin.Exec(context.Background(), fmt.Sprintf(`DROP OWNED BY %s`, rw.role))
		_, _ = w.db.Admin.Exec(context.Background(), fmt.Sprintf(`DROP ROLE IF EXISTS %s`, rw.role))
	})
	admin(fmt.Sprintf(`GRANT SELECT ON code_graphs, code_nodes, code_edges, scope_access TO %s`, rw.role))
	admin(fmt.Sprintf(`GRANT EXECUTE ON FUNCTION cb_principal(), cb_org_ok(uuid), cb_reference_org() TO %s`, rw.role))
	admin(fmt.Sprintf(`GRANT USAGE ON SCHEMA graph TO %s`, rw.role))
	admin(fmt.Sprintf(`GRANT SELECT ON graph._graphs, graph._sync_log, graph._sync_buffer TO %s`, rw.role))
	admin(fmt.Sprintf(`SELECT 1 FROM graph.grant_graph('default', '%s', 'read')`, rw.role))
	admin(fmt.Sprintf(readerFunctions, rw.role))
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
			`SELECT count(*) FROM cb_graph_shortest_path($1, $2, $3, 12)`, graph, src, dst).Scan(&n)
	})
	return n, err
}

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
		fmt.Sprintf(`SET LOCAL ROLE %s`, rw.role),
		fmt.Sprintf(`SET LOCAL SESSION AUTHORIZATION %s`, rw.role),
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

// TestPgGraphShortestPathIgnoresTenancy pins pgGraph 1.2.1's behaviour
// that cb_graph_shortest_path works around: with the tenant set to one
// graph, traverse stays in it but shortest_path follows an edge into
// another. If this starts failing after a pgGraph upgrade, tenancy now
// covers shortest_path: the workaround can go.
func TestPgGraphShortestPathIgnoresTenancy(t *testing.T) {
	rw := newReaderWorld(t)
	ctx := context.Background()
	count := func(q string) int {
		t.Helper()
		tx, err := rw.db.Admin.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `SELECT set_config('graph.tenant_setting', 'app.graph_tenant', true), set_config('app.graph_tenant', $1, true)`,
			rw.billing.graph.String()); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := tx.QueryRow(ctx, q, rw.billing.nodes["c"].String(), rw.vault.nodes["x"].String()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM graph.traverse('public.code_nodes'::regclass::oid, $1::text, 10::integer, NULL::text[], 'out'::text,
		NULL::oid[], NULL::jsonb, NULL::text, 'bfs'::text, 'node_global'::text, true, false, 1000::integer, 0::integer, 100000::integer, 100000::integer)
		WHERE $2::text IS NOT NULL`); n != 1 {
		t.Errorf("traverse from c under billing's tenant reached %d nodes, want only c", n)
	}
	if n := count(`SELECT count(*) FROM graph.shortest_path('public.code_nodes'::regclass::oid, $1::text, 'public.code_nodes'::regclass::oid, $2::text, 12, false)`); n != 2 {
		t.Errorf("shortest_path c->x under billing's tenant has %d nodes; pgGraph applied tenancy (want the 2-node path it returned in 1.2.1)", n)
	}
}
