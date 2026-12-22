package security

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
)

// nonTenantTables are global infrastructure tables. Every other table must
// have RLS enabled and forced. A new table fails this test until it is
// classified.
var nonTenantTables = []string{
	"goose_db_version", "embedding_models",
	// One deployment-wide row (00021).
	"code_change_log_settings",
	// One row per pgGraph projection (00053, 00056): how far each reaches.
	"code_graph_projections",
}

// TestEveryTenantTableHasForcedRLS enumerates every table in the schema.
func TestEveryTenantTableHasForcedRLS(t *testing.T) {
	w := newWorld(t)
	rows, err := w.db.Admin.Query(context.Background(), `
SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity,
       EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname IN ('org_id', 'repo_id', 'principal_id') AND NOT a.attisdropped)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
ORDER BY c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var name string
		var rls, force, tenantCols bool
		if err := rows.Scan(&name, &rls, &force, &tenantCols); err != nil {
			t.Fatal(err)
		}
		seen++
		if slices.Contains(nonTenantTables, name) {
			if tenantCols {
				t.Errorf("%s is listed as non-tenant but has tenant columns", name)
			}
			continue
		}
		if !rls || !force {
			t.Errorf("table %s: row security enabled=%v forced=%v; every tenant table needs both", name, rls, force)
		}
	}
	if seen < 25 {
		t.Fatalf("only %d tables enumerated", seen)
	}
}

// TestRowsAreInTheirReposOrg: every table carrying both keys ties org_id to
// the repo's (migration 00061), but for the two written before the repo's
// row exists. A new table fails this test until it is classified.
func TestRowsAreInTheirReposOrg(t *testing.T) {
	w := newWorld(t)
	rows, err := w.db.Admin.Query(context.Background(), `
SELECT c.relname,
       EXISTS (SELECT 1 FROM pg_constraint k WHERE k.conrelid = c.oid AND k.contype = 'f'
               AND k.confrelid = 'code_repos'::regclass AND cardinality(k.conkey) = 2)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') AND NOT c.relispartition AND c.relname <> 'code_repos'
  AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'repo_id' AND NOT a.attisdropped)
  AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'org_id' AND NOT a.attisdropped)
ORDER BY c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var name string
		var keyed bool
		if err := rows.Scan(&name, &keyed); err != nil {
			t.Fatal(err)
		}
		seen++
		if before := slices.Contains([]string{"code_ingest_uploads", "code_finding_style"}, name); keyed == before {
			t.Errorf("%s: (repo_id, org_id) keyed to code_repos = %v", name, keyed)
		}
	}
	if seen < 15 {
		t.Fatalf("only %d tables enumerated", seen)
	}
}

// TestRuntimeRolesAreNotPrivileged: the app and worker roles cannot bypass
// RLS or own tables, and serve/worker refuse a role that could.
func TestRuntimeRolesAreNotPrivileged(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if err := postgres.CheckRuntimeRole(ctx, w.db.App, postgres.RoleApp); err != nil {
		t.Fatalf("app role: %v", err)
	}
	if err := postgres.CheckRuntimeRole(ctx, w.db.Worker, postgres.RoleWorker); err != nil {
		t.Fatalf("worker role: %v", err)
	}
	for name, pool := range map[string]*pgxpool.Pool{"superuser": w.db.Admin, "operator": w.db.Operator} {
		if err := postgres.CheckRuntimeRole(ctx, pool, postgres.RoleApp); err == nil {
			t.Fatalf("%s accepted as the app role", name)
		}
	}
	if err := postgres.CheckRuntimeRole(ctx, w.db.Worker, postgres.RoleApp); err == nil {
		t.Fatal("worker role accepted as the app role")
	}
}

// seed gives payments and billing a graph each, and acme private module
// patterns.
func (w *world) seed() (payments, billing codeGraph) {
	w.t.Helper()
	payments = w.newCodeGraph(w.owner, "acme/platform/payments", "payments", "main", "p1", "p2")
	billing = w.newCodeGraph(w.owner, "acme/platform/billing", "billing", "main", "b1", "b2")
	if _, err := reference.NewPrivateModulesSettings(w.db.App).Set(context.Background(), &w.owner, w.scopes["acme"].OrgID, "github.com/acme/*"); err != nil {
		w.t.Fatal(err)
	}
	return payments, billing
}

var seededTables = []string{"code_repos", "code_graphs", "code_nodes", "code_edges", "org_private_modules"}

// TestMissingIdentitySeesNothing: with app.principal_id unset (or empty, or
// the nil UUID), every tenant table is empty to the app role, inside and
// outside a transaction, whatever grants the transaction claims.
func TestMissingIdentitySeesNothing(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	payments, _ := w.seed()
	for _, id := range []string{"", "00000000-0000-0000-0000-000000000000"} {
		tx, err := w.db.App.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.principal_id', $1, true),
			set_config('app.read_repos', $2, true), set_config('app.admin_repos', $2, true),
			set_config('app.read_orgs', $3, true), set_config('app.admin_orgs', $3, true)`,
			id, "{"+payments.scope.String()+"}", "{"+w.scopes["acme"].OrgID.String()+"}"); err != nil {
			t.Fatal(err)
		}
		var none bool
		if err := tx.QueryRow(ctx, "SELECT cb_principal() IS NULL").Scan(&none); err != nil || !none {
			t.Errorf("principal %q: cb_principal() is not NULL (%v)", id, err)
		}
		for _, table := range seededTables {
			var n int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			if n != 0 {
				t.Errorf("principal %q sees %d rows of %s", id, n, table)
			}
		}
		_ = tx.Rollback(ctx)
	}
	// A principal with no grants sees nothing either; the owner, all.
	for _, table := range seededTables {
		if n := w.count(w.nobody, "SELECT count(*) FROM "+table); n != 0 {
			t.Errorf("a principal with no grants sees %d rows of %s", n, table)
		}
		if n := w.count(w.owner, "SELECT count(*) FROM "+table); n == 0 {
			t.Errorf("control: the owner sees no rows of %s", table)
		}
	}
	// Outside a transaction (the TxGuard counts this; reset it after).
	var n int
	if err := w.db.App.QueryRow(ctx, "SELECT count(*) FROM code_nodes").Scan(&n); err != nil || n != 0 {
		t.Fatalf("code_nodes outside a transaction: %d %v", n, err)
	}
	w.db.Guard.Reset()
}

// TestCrossTenantRawSQL: an attacker running arbitrary SQL as the app role
// under a fixed identity cannot read another repo's rows, cannot write
// into a repo it may only read, cannot administer a repo it may only
// write, and cannot move rows into another org or the reference tier.
func TestCrossTenantRawSQL(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	payments, billing := w.seed()
	tier, _, err := reference.InitTier(ctx, w.db.Operator)
	if err != nil {
		t.Fatal(err)
	}

	attacker := w.billingWriter
	for _, q := range []string{
		"SELECT count(*) FROM code_repos WHERE id = $1",
		"SELECT count(*) FROM code_graphs WHERE repo_id = $1",
		"SELECT count(*) FROM code_nodes WHERE repo_id = $1",
		"SELECT count(*) FROM code_edges WHERE repo_id = $1",
	} {
		if n := w.count(attacker, q, payments.scope); n != 0 {
			t.Errorf("%q: billing writer sees %d payments rows", q, n)
		}
		if n := w.count(w.paymentsReader, q, payments.scope); n == 0 {
			t.Errorf("%q: control: payments reader sees nothing", q)
		}
	}
	if n := w.count(w.globexOwner, "SELECT count(*) FROM org_private_modules"); n != 0 {
		t.Errorf("another organization reads acme's private modules: %d", n)
	}

	refused := func(who string, p access.Caller, name, sql string, args ...any) {
		t.Helper()
		var n int64 = -1
		err := w.asApp(p, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, sql, args...)
			n = tag.RowsAffected()
			return err
		})
		if err == nil && n > 0 {
			t.Errorf("%s: %s succeeded on %d rows", who, name, n)
		}
	}
	acme, globex := w.scopes["acme"].OrgID, w.scopes["globex"].OrgID
	// Another repo, read or not.
	for _, p := range []access.Caller{attacker, w.paymentsReader} {
		refused(p.DisplayName, p, "a graph in payments", `
INSERT INTO code_graphs (org_id, repo_id, ref, created_by) VALUES ($1, $2, 'evil', cb_principal())`, acme, payments.scope)
		refused(p.DisplayName, p, "a node in payments' graph", `
INSERT INTO code_nodes (org_id, repo_id, graph_id, key, kind, name, file_path, language)
VALUES ($1, $2, $3, 'evil', 'function', 'evil', 'x.go', 'go')`, acme, payments.scope, payments.graph)
		refused(p.DisplayName, p, "rewriting payments' nodes", "UPDATE code_nodes SET name = 'x' WHERE repo_id = $1", payments.scope)
		refused(p.DisplayName, p, "deleting payments' nodes", "DELETE FROM code_nodes WHERE repo_id = $1", payments.scope)
		refused(p.DisplayName, p, "moving payments' graph", "UPDATE code_graphs SET repo_id = $2 WHERE repo_id = $1", payments.scope, billing.scope)
	}
	// A repo it writes but does not administer.
	refused("payments writer", w.paymentsWriter, "fetching dependencies", "UPDATE code_repos SET fetch_dependencies = true WHERE id = $1", payments.scope)
	refused("payments writer", w.paymentsWriter, "turning on style findings", `
INSERT INTO code_finding_style (repo_id, org_id, enabled_by) VALUES ($1, $2, cb_principal())`, payments.scope, acme)
	refused("payments maintainer", w.paymentsMaint, "setting acme's private modules", `
UPDATE org_private_modules SET patterns = '*', updated_by = cb_principal() WHERE org_id = $1`, acme)
	// Rows labelled with another org, or the reference tier's: the tier is
	// read by every principal and resolved into by every graph.
	for org, name := range map[uuid.UUID]string{globex: "globex", tier.OrgID: "the reference tier"} {
		refused("billing writer", attacker, "a node of its own graph in "+name, `
INSERT INTO code_nodes (org_id, repo_id, graph_id, key, kind, name, file_path, language, reference)
VALUES ($1, $2, $3, 'evil', 'function', 'evil', 'x.go', 'go', $1::uuid IS NOT DISTINCT FROM cb_reference_org())`,
			org, billing.scope, billing.graph)
		refused("billing writer", attacker, "a graph of its own repo in "+name, `
INSERT INTO code_graphs (org_id, repo_id, ref, created_by) VALUES ($1, $2, 'evil', cb_principal())`, org, billing.scope)
	}
	fresh := withNewRepo(attacker)
	refused("billing writer", fresh, "a new repo in the reference tier", `
INSERT INTO code_repos (id, org_id, name, created_by) VALUES ($1, $2, 'evil', cb_principal())`, fresh.Grants.WriteRepos[len(fresh.Grants.WriteRepos)-1], tier.OrgID)
	refused("billing writer", fresh, "a new repo in an org it does not read", `
INSERT INTO code_repos (id, org_id, name, created_by) VALUES ($1, $2, 'evil', cb_principal())`, fresh.Grants.WriteRepos[len(fresh.Grants.WriteRepos)-1], globex)
	refused("payments maintainer", w.paymentsMaint, "moving its repo to the reference tier",
		"UPDATE code_repos SET org_id = $2 WHERE id = $1", payments.scope, tier.OrgID)
	if n := w.count(w.globexOwner, "SELECT count(*) FROM code_nodes WHERE key = 'evil'"); n != 0 {
		t.Errorf("a planted node is public: %d", n)
	}
}

// withNewRepo is p granted write on one more repo, which has no row yet.
func withNewRepo(p access.Caller) access.Caller {
	p.Grants.WriteRepos = append(slices.Clone(p.Grants.WriteRepos), uuid.New())
	return p
}

// TestIdentityVariableIsTheTrustBoundary documents the residual risk: the
// app role sets the request's identity and grants itself, so SQL injected
// into the app process could claim another repo. RLS does not defend
// against that; parameterized queries and the Go layer do (see threat
// model).
func TestIdentityVariableIsTheTrustBoundary(t *testing.T) {
	w := newWorld(t)
	payments, _ := w.seed()
	q := "SELECT count(*) FROM code_graphs WHERE repo_id = $1"
	if n := w.count(w.billingWriter, q, payments.scope); n != 0 {
		t.Fatal("billing writer reads payments")
	}
	n := 0
	_ = w.asApp(w.billingWriter, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), "SELECT set_config('app.read_repos', $1, true)", "{"+payments.scope.String()+"}"); err != nil {
			return err
		}
		return tx.QueryRow(context.Background(), q, payments.scope).Scan(&n)
	})
	if n != 1 {
		t.Fatal("expected claiming a repo by resetting app.read_repos to work; update the threat model if this changed")
	}
}

// TestWorkerRoleIsNarrow: the worker reads what it embeds and nothing else.
func TestWorkerRoleIsNarrow(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.seed()
	for _, sql := range []string{
		"SELECT count(*) FROM code_repos",
		"SELECT count(*) FROM code_blobs",
		"SELECT count(*) FROM code_findings",
		"SELECT count(*) FROM org_private_modules",
		"SELECT count(*) FROM code_ingest_uploads",
	} {
		var n int
		if err := w.db.Worker.QueryRow(ctx, sql).Scan(&n); err == nil {
			t.Errorf("worker may run %q", sql)
		}
	}
	tx, err := w.db.Worker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "UPDATE code_nodes SET name = 'x'"); err == nil {
		t.Error("worker updated code nodes")
	}
}

// TestDefinerFunctionsPinSearchPath: PostgreSQL searches pg_temp first for
// tables unless search_path names it, and every role may create temporary
// tables by default. A definer function whose search_path omits pg_temp,
// or does not put it last, would read the caller's temporary shadow of a
// table it trusts.
func TestDefinerFunctionsPinSearchPath(t *testing.T) {
	w := newWorld(t)
	rows, err := w.db.Admin.Query(context.Background(), `
SELECT p.proname, coalesce(array_to_string(p.proconfig, ';'), '')
FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE n.nspname = 'public' AND p.prosecdef ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var name, config string
		if err := rows.Scan(&name, &config); err != nil {
			t.Fatal(err)
		}
		seen++
		if !strings.Contains(config, "search_path=pg_catalog, public, pg_temp") {
			t.Errorf("%s: definer function with %q", name, config)
		}
	}
	if seen < 20 {
		t.Fatalf("only %d definer functions enumerated", seen)
	}
}

// TestFunctionsIgnoreTempTables: raw SQL under the app role's own identity
// cannot shadow the tables the graph readers trust to reach another repo.
func TestFunctionsIgnoreTempTables(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	payments, _ := w.seed()
	forged := -1
	err := w.asApp(w.billingWriter, func(tx pgx.Tx) error {
		for _, sql := range []string{
			"CREATE TEMP TABLE code_graphs (LIKE public.code_graphs)",
			"INSERT INTO code_graphs SELECT * FROM public.code_graphs",
			"CREATE TEMP TABLE code_repos (LIKE public.code_repos)",
		} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				forged = 0 // refused
				return nil
			}
		}
		return tx.QueryRow(ctx, "SELECT count(*) FROM cb_graph_traverse($1, $2, 10, NULL, 'any', 1000)",
			payments.graph, payments.nodes["p1"]).Scan(&forged)
	})
	if err != nil && forged != 0 {
		forged = 0 // the traverse refused the graph
	}
	if forged > 0 {
		t.Errorf("a temporary shadow reached payments' graph: %d rows", forged)
	}
}
