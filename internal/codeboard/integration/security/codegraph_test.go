package security

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// codeGraph is one repository graph written through the app role.
type codeGraph struct {
	scope uuid.UUID
	graph uuid.UUID
	nodes map[string]uuid.UUID // extractor key -> id
}

// asAppCommit is asApp, but commits: pgGraph replays only committed changes.
func (w *world) asAppCommit(p memory.Principal, fn func(tx pgx.Tx) error) error {
	ctx := context.Background()
	tx, err := w.db.App.Begin(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	org := ""
	if p.OrgID != uuid.Nil {
		org = p.OrgID.String()
	}
	if _, err := tx.Exec(ctx, "SELECT set_config('app.principal_id', $1, true), set_config('app.auth_method', $2, true), set_config('app.org_id', $3, true)",
		p.ID.String(), p.AuthMethod, org); err != nil {
		w.t.Fatal(err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// newCodeGraph creates repo/ref in scope as p, with a chain of nodes linked
// by calls edges (keys[0] -> keys[1] -> ...), and commits.
func (w *world) newCodeGraph(p memory.Principal, scope, repo, ref string, keys ...string) codeGraph {
	w.t.Helper()
	ctx := context.Background()
	sc := w.scopes[scope]
	g := codeGraph{scope: sc.ID, nodes: map[string]uuid.UUID{}}
	err := w.asAppCommit(p, func(tx pgx.Tx) error {
		var repoID uuid.UUID
		if err := tx.QueryRow(ctx, `
INSERT INTO code_repos (org_id, scope_id, name, created_by) VALUES ($1, $2, $3, cb_principal())
ON CONFLICT (scope_id, name) DO NOTHING`, sc.OrgID, sc.ID, repo).Scan(); err != nil && err != pgx.ErrNoRows {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM code_repos WHERE scope_id = $1 AND name = $2`, sc.ID, repo).Scan(&repoID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
INSERT INTO code_graphs (org_id, scope_id, repo_id, ref, created_by) VALUES ($1, $2, $3, $4, cb_principal()) RETURNING id`,
			sc.OrgID, sc.ID, repoID, ref).Scan(&g.graph); err != nil {
			return err
		}
		for _, k := range keys {
			id, err := insertCodeNode(tx, sc.OrgID, sc.ID, g.graph, k)
			if err != nil {
				return err
			}
			g.nodes[k] = id
		}
		for i := 1; i < len(keys); i++ {
			if err := insertCodeEdge(tx, sc.OrgID, sc.ID, g.graph, g.nodes[keys[i-1]], g.nodes[keys[i]]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		w.t.Fatalf("create code graph %s/%s in %s: %v", repo, ref, scope, err)
	}
	return g
}

func insertCodeNode(tx pgx.Tx, org, scope, graph uuid.UUID, key string) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(context.Background(), `
INSERT INTO code_nodes (org_id, scope_id, graph_id, key, kind, name, file_path, language, reference)
VALUES ($1, $2, $3, $4, 'function', $4, 'main.go', 'go', $1::uuid IS NOT DISTINCT FROM cb_reference_org()) RETURNING id`, org, scope, graph, key).Scan(&id)
	return id, err
}

func insertCodeEdge(tx pgx.Tx, org, scope, graph, src, dst uuid.UUID) error {
	_, err := tx.Exec(context.Background(), `
INSERT INTO code_edges (org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path, reference)
VALUES ($1, $2, $3, $4, $5, 'calls', 'extracted', 100, 'main.go', $1::uuid IS NOT DISTINCT FROM cb_reference_org())`, org, scope, graph, src, dst)
	return err
}

// traverse returns the node keys p reaches from seed through pgGraph, by
// way of cb_graph_traverse (migration 00051), as codegraph does. The seed's
// graph is looked up as the admin: a caller who cannot read it is refused
// by the function, which counts as reaching nothing.
func (w *world) traverse(p memory.Principal, seed uuid.UUID) []string {
	w.t.Helper()
	var keys []string
	graph := w.graphOf(seed)
	err := w.asApp(p, func(tx pgx.Tx) error {
		rows, err := tx.Query(context.Background(), `
SELECT n.key FROM cb_graph_traverse($1, $2, 10, NULL, 'out', 1000) t
JOIN code_nodes n ON n.id = t.node_id`, graph, seed)
		if err != nil {
			return err
		}
		keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		if isRefused(err) {
			return nil
		}
		w.t.Fatalf("traverse as %s: %v", p.DisplayName, err)
	}
	slices.Sort(keys)
	return keys
}

// graphOf is the graph of node, read as the admin.
func (w *world) graphOf(node uuid.UUID) uuid.UUID {
	w.t.Helper()
	var g uuid.UUID
	if err := w.db.Admin.QueryRow(context.Background(), `SELECT graph_id FROM code_nodes WHERE id = $1`, node).Scan(&g); err != nil {
		w.t.Fatal(err)
	}
	return g
}

// isRefused reports insufficient_privilege, which the reader functions
// raise for a graph the caller cannot read.
func isRefused(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}

// pathLen returns the number of steps pgGraph's shortest path has for p
// (0 when p sees no path).
func (w *world) pathLen(p memory.Principal, from, to uuid.UUID) int {
	w.t.Helper()
	var n int
	err := w.asApp(p, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM cb_graph_shortest_path($1, $2, $3, 20, NULL)`,
			w.graphOf(from), from, to).Scan(&n)
	})
	if err != nil && !isRefused(err) {
		w.t.Fatalf("shortest path as %s: %v", p.DisplayName, err)
	}
	return n
}

// TestCodeGraphTraversalFollowsScopeAccess: pgGraph topology reads apply the
// caller's RLS on code_nodes and code_edges, so traversal and shortest paths
// never reach another tenant's graph or a scope the caller cannot read, and
// rows committed after the migration's graph.build() are visible without a
// rebuild.
func TestCodeGraphTraversalFollowsScopeAccess(t *testing.T) {
	w := newWorld(t)
	billing := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b", "c")
	vault := w.newCodeGraph(w.globexOwner, "globex/vault", "vault", "main", "x", "y")

	if got := w.traverse(w.billingWriter, billing.nodes["a"]); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("billing writer traversal = %v, want [a b c]", got)
	}
	if n := w.pathLen(w.billingWriter, billing.nodes["a"], billing.nodes["c"]); n != 3 {
		t.Fatalf("billing writer shortest path a->c has %d steps, want 3", n)
	}
	// A cascading maintainer on the organization reads the project's graph.
	if got := w.traverse(w.owner, billing.nodes["a"]); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("org owner traversal = %v, want [a b c]", got)
	}
	if got := w.traverse(w.globexOwner, vault.nodes["x"]); !slices.Equal(got, []string{"x", "y"}) {
		t.Fatalf("globex owner traversal = %v, want [x y]", got)
	}

	for _, c := range []struct {
		who  memory.Principal
		seed uuid.UUID
		why  string
	}{
		{w.globexOwner, billing.nodes["a"], "another tenant"},
		{w.billingWriter, vault.nodes["x"], "another tenant"},
		{w.paymentsWriter, billing.nodes["a"], "sibling project"},
		{w.teamReader, billing.nodes["a"], "non-cascading team membership does not reach the project"},
		{w.nobody, billing.nodes["a"], "no membership"},
	} {
		if got := w.traverse(c.who, c.seed); len(got) != 0 {
			t.Errorf("%s (%s) reached %v", c.who.DisplayName, c.why, got)
		}
	}
	if n := w.pathLen(w.paymentsWriter, billing.nodes["a"], billing.nodes["c"]); n != 0 {
		t.Errorf("payments writer found a %d-step path in billing's graph", n)
	}
	// graph.search is not wrapped: with code_nodes tenanted (migration
	// 00051), a call without a tenant is refused, and with one RLS still
	// applies to the app role. Either way, nothing of billing.
	var found int
	err := w.asApp(w.globexOwner, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM graph.search('name', 'a', 'public.code_nodes'::regclass, 'exact')`).Scan(&found)
	})
	if err == nil && found != 0 {
		t.Errorf("globex owner found %d billing nodes through graph.search", found)
	}
}

// TestCodeGraphPathEdgesFollowScopeAccess: graph_path's mixed-direction
// search, the group (hyperedge) queries and the monitor queries (metrics,
// alerts and the code defining them) read code_edges directly rather
// than through pgGraph, so they must apply the caller's RLS as traversal
// does: another tenant, a sibling project and a principal without
// membership get no edges, groups or members even with the graph's id and
// node ids in hand.
func TestCodeGraphPathEdgesFollowScopeAccess(t *testing.T) {
	w := newWorld(t)
	billing := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b", "c")
	ids := []uuid.UUID{billing.nodes["a"], billing.nodes["b"], billing.nodes["c"]}
	edges := func(p memory.Principal) (out, in int) {
		t.Helper()
		err := w.asApp(p, func(tx pgx.Tx) error {
			q := db.New(tx)
			o, err := q.CodePathEdgesFrom(context.Background(), db.CodePathEdgesFromParams{GraphID: billing.graph, Ids: ids, Kinds: []string{}, Skip: []string{}})
			if err != nil {
				return err
			}
			i, err := q.CodePathEdgesTo(context.Background(), db.CodePathEdgesToParams{GraphID: billing.graph, Ids: ids, Kinds: []string{}, Skip: []string{}})
			out, in = len(o), len(i)
			return err
		})
		if err != nil {
			t.Fatalf("path edges as %s: %v", p.DisplayName, err)
		}
		return out, in
	}
	// A member edge makes a a group of b and c, for the group queries.
	if err := w.asAppCommit(w.billingWriter, func(tx pgx.Tx) error {
		sc := w.scopes["acme/platform/billing"]
		for _, m := range []string{"b", "c"} {
			if _, err := tx.Exec(context.Background(), `
INSERT INTO code_edges (org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path)
VALUES ($1, $2, $3, $4, $5, 'member', 'inferred', 60, 'main.go')`, sc.OrgID, sc.ID, billing.graph, billing.nodes["a"], billing.nodes[m]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	groups := func(p memory.Principal) (gs, ms int) {
		t.Helper()
		err := w.asApp(p, func(tx pgx.Tx) error {
			q := db.New(tx)
			g, err := q.CodeGroupsOf(context.Background(), db.CodeGroupsOfParams{GraphID: billing.graph, Ids: ids, Paths: []string{"main.go"}, MaxRows: 10})
			if err != nil {
				return err
			}
			m, err := q.CodeGroupMembers(context.Background(), db.CodeGroupMembersParams{GraphID: billing.graph, Groups: []uuid.UUID{billing.nodes["a"]}})
			gs, ms = len(g), len(m)
			return err
		})
		if err != nil {
			t.Fatalf("groups as %s: %v", p.DisplayName, err)
		}
		return gs, ms
	}
	if gs, ms := groups(w.billingWriter); gs != 1 || ms != 2 {
		t.Fatalf("billing writer sees %d groups with %d members, want 1 and 2", gs, ms)
	}
	if out, in := edges(w.billingWriter); out != 4 || in != 4 {
		t.Fatalf("billing writer sees %d outgoing and %d incoming path edges, want 4 and 4", out, in)
	}
	monitorEdges := func(p memory.Principal) (out, in int) {
		t.Helper()
		kinds := []string{"calls", "member"}
		err := w.asApp(p, func(tx pgx.Tx) error {
			q := db.New(tx)
			o, err := q.CodeMonitorEdgesFrom(context.Background(), db.CodeMonitorEdgesFromParams{GraphID: billing.graph, Ids: ids, Kinds: kinds})
			if err != nil {
				return err
			}
			i, err := q.CodeMonitorEdgesTo(context.Background(), db.CodeMonitorEdgesToParams{GraphID: billing.graph, Ids: ids, Kinds: kinds})
			out, in = len(o), len(i)
			return err
		})
		if err != nil {
			t.Fatalf("monitor edges as %s: %v", p.DisplayName, err)
		}
		return out, in
	}
	if out, in := monitorEdges(w.billingWriter); out != 4 || in != 4 {
		t.Fatalf("billing writer sees %d outgoing and %d incoming monitor edges, want 4 and 4", out, in)
	}
	for _, c := range []struct {
		who memory.Principal
		why string
	}{
		{w.globexOwner, "another tenant"},
		{w.paymentsWriter, "sibling project"},
		{w.teamReader, "non-cascading team membership does not reach the project"},
		{w.nobody, "no membership"},
	} {
		if out, in := edges(c.who); out != 0 || in != 0 {
			t.Errorf("%s (%s) read %d outgoing and %d incoming path edges of billing's graph", c.who.DisplayName, c.why, out, in)
		}
		if gs, ms := groups(c.who); gs != 0 || ms != 0 {
			t.Errorf("%s (%s) read %d groups and %d members of billing's graph", c.who.DisplayName, c.why, gs, ms)
		}
		if out, in := monitorEdges(c.who); out != 0 || in != 0 {
			t.Errorf("%s (%s) read %d outgoing and %d incoming monitor edges of billing's graph", c.who.DisplayName, c.why, out, in)
		}
	}
}

// TestCodeGraphEdgesNeverCrossScopes: even a principal who can write both
// scopes cannot link one scope's graph to another's, so traversal of a
// readable graph can never lead into an unreadable one.
func TestCodeGraphEdgesNeverCrossScopes(t *testing.T) {
	w := newWorld(t)
	billing := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b")
	err := w.asAppCommit(w.owner, func(tx pgx.Tx) error {
		vault := w.scopes["acme/platform/payments"]
		var repo, graph uuid.UUID
		if err := tx.QueryRow(context.Background(), `
INSERT INTO code_repos (org_id, scope_id, name, created_by) VALUES ($1, $2, 'pay', cb_principal()) RETURNING id`,
			vault.OrgID, vault.ID).Scan(&repo); err != nil {
			return err
		}
		if err := tx.QueryRow(context.Background(), `
INSERT INTO code_graphs (org_id, scope_id, repo_id, ref, created_by) VALUES ($1, $2, $3, 'main', cb_principal()) RETURNING id`,
			vault.OrgID, vault.ID, repo).Scan(&graph); err != nil {
			return err
		}
		hidden, err := insertCodeNode(tx, vault.OrgID, vault.ID, graph, "hidden")
		if err != nil {
			return err
		}
		return insertCodeEdge(tx, vault.OrgID, billing.scope, billing.graph, billing.nodes["b"], hidden)
	})
	if err == nil {
		t.Fatal("an edge from billing's graph into payments' graph was accepted")
	}
}

// TestCodeGraphWriteBoundaries: graph contents are written only by writers
// of the owning scope, endpoints stay in one graph, identity columns never
// change, and the ingest log is append-only.
func TestCodeGraphWriteBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	main := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b")
	dev := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "dev", "d")
	billing := w.scopes["acme/platform/billing"]
	payments := w.scopes["acme/platform/payments"]
	vault := w.scopes["globex/vault"]

	refused := func(name string, p memory.Principal, fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := w.asApp(p, fn); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	refused("reader creates a repository", w.paymentsReader, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO code_repos (org_id, scope_id, name, created_by) VALUES ($1, $2, 'r', cb_principal())`,
			payments.OrgID, payments.ID)
		return err
	})
	refused("writer creates a repository in another tenant", w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO code_repos (org_id, scope_id, name, created_by) VALUES ($1, $2, 'r', cb_principal())`,
			vault.OrgID, vault.ID)
		return err
	})
	refused("repository attributed to someone else", w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO code_repos (org_id, scope_id, name, created_by) VALUES ($1, $2, 'r', $3)`,
			billing.OrgID, billing.ID, w.owner.ID)
		return err
	})
	refused("writer adds a node to a sibling project's scope", w.billingWriter, func(tx pgx.Tx) error {
		_, err := insertCodeNode(tx, payments.OrgID, payments.ID, main.graph, "n")
		return err
	})
	refused("payments writer adds a node to billing's graph", w.paymentsWriter, func(tx pgx.Tx) error {
		_, err := insertCodeNode(tx, billing.OrgID, billing.ID, main.graph, "n")
		return err
	})
	refused("edge between two graphs of the same scope", w.billingWriter, func(tx pgx.Tx) error {
		return insertCodeEdge(tx, billing.OrgID, billing.ID, main.graph, main.nodes["a"], dev.nodes["d"])
	})
	refused("node moved to another graph", w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE code_nodes SET graph_id = $1 WHERE id = $2`, dev.graph, main.nodes["a"])
		return err
	})
	refused("node moved to another scope", w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE code_nodes SET scope_id = $1 WHERE id = $2`, payments.ID, main.nodes["a"])
		return err
	})
	refused("graph analytics written by the app", w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE code_nodes SET hub_score = 1 WHERE id = $1`, main.nodes["a"])
		return err
	})
	refused("pgGraph rebuild by the app", w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT graph.build()`)
		return err
	})

	// Readers of another scope cannot delete: the delete matches no rows.
	if err := w.asApp(w.paymentsWriter, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM code_nodes WHERE graph_id = $1`, main.graph)
		if err == nil && tag.RowsAffected() != 0 {
			t.Errorf("payments writer deleted %d billing nodes", tag.RowsAffected())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// The owning writer can replace a file's records (ingest).
	if err := w.asApp(w.billingWriter, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM code_nodes WHERE graph_id = $1 AND file_path = 'main.go'`, main.graph)
		if err == nil && tag.RowsAffected() != 2 {
			t.Errorf("billing writer deleted %d nodes, want 2", tag.RowsAffected())
		}
		return err
	}); err != nil {
		t.Fatalf("billing writer replacing a file: %v", err)
	}

	// The ingest log is append-only, for the operator too.
	sha := "0123456789abcdef0123456789abcdef01234567"
	if err := w.asAppCommit(w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO code_graph_commits (org_id, scope_id, graph_id, commit_sha, full_extract, files_changed, files_removed,
    nodes_written, edges_written, extractor, ingested_by)
VALUES ($1, $2, $3, $4, true, 1, 0, 2, 1, 'codeboard/1', cb_principal())`, billing.OrgID, billing.ID, main.graph, sha)
		return err
	}); err != nil {
		t.Fatalf("log an ingest: %v", err)
	}
	refused("ingest attributed to someone else", w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO code_graph_commits (org_id, scope_id, graph_id, commit_sha, full_extract, files_changed, files_removed,
    nodes_written, edges_written, extractor, ingested_by)
VALUES ($1, $2, $3, $4, true, 1, 0, 2, 1, 'codeboard/1', $5)`, billing.OrgID, billing.ID, main.graph, sha, w.owner.ID)
		return err
	})
	for _, stmt := range []string{
		`UPDATE code_graph_commits SET files_changed = 9`,
		`DELETE FROM code_graph_commits`,
		`TRUNCATE code_graph_commits`,
	} {
		if _, err := w.db.Operator.Exec(ctx, stmt); err == nil {
			t.Errorf("operator: %s accepted on the append-only ingest log", stmt)
		}
	}
}

// TestCodeGraphChangeLogBoundaries: an ingest's change log (migration
// 00019) is written only in the ingest's own transaction, by the writer
// who logged the ingest, is read like the rest of the graph, and is
// append-only for everyone.
func TestCodeGraphChangeLogBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	main := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b")
	billing := w.scopes["acme/platform/billing"]
	payments := w.scopes["acme/platform/payments"]
	billingReader := w.member("Billing reader", "acme/platform/billing", memory.RoleReader, false)
	const sha = "0123456789abcdef0123456789abcdef01234567"
	const logChange = `
INSERT INTO code_graph_changes (commit_id, seq, org_id, scope_id, graph_id, change, item, kind, key, file_path)
VALUES ($1, $2, $3, $4, $5, 'removed', 'node', 'function', 'main.go::gone', 'main.go')`

	// The writer logs an ingest and its changes in one transaction.
	var commit uuid.UUID
	if err := w.asAppCommit(w.billingWriter, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
INSERT INTO code_graph_commits (org_id, scope_id, graph_id, commit_sha, full_extract, files_changed, files_removed,
    nodes_written, edges_written, extractor, ingested_by, state_version, nodes_added, nodes_removed, nodes_changed,
    edges_added, edges_removed)
VALUES ($1, $2, $3, $4, false, 1, 0, 2, 1, 'codeboard/1', cb_principal(), 2, 0, 1, 0, 0, 0) RETURNING id`,
			billing.OrgID, billing.ID, main.graph, sha).Scan(&commit); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, logChange, commit, 0, billing.OrgID, billing.ID, main.graph)
		return err
	}); err != nil {
		t.Fatalf("log an ingest with its changes: %v", err)
	}

	refused := func(name string, p memory.Principal, fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := w.asApp(p, fn); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	refused("a change appended to an earlier ingest", w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, logChange, commit, 1, billing.OrgID, billing.ID, main.graph)
		return err
	})
	refused("a change logged by a writer of another scope", w.paymentsWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, logChange, commit, 1, payments.OrgID, payments.ID, main.graph)
		return err
	})
	refused("a change logged by a reader", billingReader, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, logChange, commit, 1, billing.OrgID, billing.ID, main.graph)
		return err
	})
	count := func(p memory.Principal) int {
		var n int
		if err := w.asApp(p, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM code_graph_changes WHERE graph_id = $1`, main.graph).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(billingReader); n != 1 {
		t.Errorf("billing reader sees %d changes, want 1", n)
	}
	if n := count(w.paymentsWriter); n != 0 {
		t.Errorf("payments writer sees %d billing changes", n)
	}
	for _, stmt := range []string{
		`UPDATE code_graph_changes SET key = 'x'`,
		`DELETE FROM code_graph_changes`,
		`TRUNCATE code_graph_changes`,
	} {
		if _, err := w.db.Operator.Exec(ctx, stmt); err == nil {
			t.Errorf("operator: %s accepted on the append-only change log", stmt)
		}
	}

	// Retention (migration 00021): rows of an ingest past retention, and
	// only those, may be deleted; the graph worker prunes them.
	var old uuid.UUID
	if err := w.db.Operator.QueryRow(ctx, `
INSERT INTO code_graph_commits (org_id, scope_id, graph_id, commit_sha, full_extract, files_changed, files_removed,
    nodes_written, edges_written, extractor, ingested_by, ingested_at, state_version)
VALUES ($1, $2, $3, $4, false, 1, 0, 1, 0, 'codeboard/1', $5, now() - interval '200 days', 3) RETURNING id`,
		billing.OrgID, billing.ID, main.graph, "fedcba9876543210fedcba9876543210fedcba98", w.owner.ID).Scan(&old); err != nil {
		t.Fatal(err)
	}
	for seq := range 2 {
		if _, err := w.db.Operator.Exec(ctx, `
INSERT INTO code_graph_changes (commit_id, seq, org_id, scope_id, graph_id, change, item, kind, key, file_path)
VALUES ($1, $2, $3, $4, $5, 'added', 'node', 'function', 'old.go::f', 'old.go')`, old, seq, billing.OrgID, billing.ID, main.graph); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.db.Operator.Exec(ctx, `UPDATE code_graph_changes SET key = 'x' WHERE commit_id = $1`, old); err == nil {
		t.Error("operator updated an expired change row")
	}
	if err := w.asApp(billingReader, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT cb_prune_code_graph_changes(10)`)
		return err
	}); err == nil {
		t.Error("app role pruned the change log")
	}
	for i, want := range []int64{1, 1, 0} {
		var n int64
		if err := w.db.Graph.QueryRow(ctx, `SELECT cb_prune_code_graph_changes(1)`).Scan(&n); err != nil || n != want {
			t.Fatalf("prune %d: %d rows, %v; want %d", i, n, err, want)
		}
	}
	if n := count(billingReader); n != 1 {
		t.Errorf("the recent change row is gone: %d left", n)
	}
}

// TestGraphRoleIsNarrow: the graph maintenance role (a pgGraph
// administrator) writes analytics columns and runs maintenance, and nothing
// else. In particular it cannot plant objects in schema graph, where a
// better-matching overload of a pgGraph function would run inside the app
// role's transactions.
func TestGraphRoleIsNarrow(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	g := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b")
	if err := postgres.CheckRuntimeRole(ctx, w.db.Graph, postgres.RoleGraph); err != nil {
		t.Fatalf("graph role: %v", err)
	}
	for name, pool := range map[string]*pgxpool.Pool{"app": w.db.App, "worker": w.db.Worker, "mirror": w.db.Mirror} {
		if err := postgres.CheckRuntimeRole(ctx, pool, postgres.RoleGraph); err == nil {
			t.Errorf("%s role accepted as the graph role", name)
		}
	}
	if _, err := w.db.Graph.Exec(ctx, `UPDATE code_nodes SET degree = 7, community = 1 WHERE graph_id = $1`, g.graph); err != nil {
		t.Fatalf("graph role analytics update: %v", err)
	}
	if _, err := w.db.Graph.Exec(ctx, `UPDATE code_graphs SET analytics_due = false WHERE id = $1`, g.graph); err != nil {
		t.Fatalf("graph role clears analytics_due: %v", err)
	}
	if _, err := w.db.Graph.Exec(ctx, `SELECT * FROM graph.maintenance()`); err != nil {
		t.Fatalf("graph role maintenance: %v", err)
	}
	// Pruning pgGraph's sync log (migration 00031) needs its heartbeat and
	// projection_gc(), which reads pgGraph's retention catalog, deletes log
	// rows and records the floor as the caller.
	if _, err := w.db.Graph.Exec(ctx, `SELECT * FROM graph.sync_health()`); err != nil {
		t.Fatalf("graph role sync_health: %v", err)
	}
	if _, err := w.db.Graph.Exec(ctx, `SELECT * FROM graph.projection_gc()`); err != nil {
		t.Fatalf("graph role projection_gc: %v", err)
	}
	for _, stmt := range []string{
		// In pgGraph's catalog it may delete applied log rows and move the
		// prune floor, nothing else.
		`INSERT INTO graph._sync_log (op, table_oid, table_name, pk) VALUES ('I', 0, 'x', 'x')`,
		`UPDATE graph._sync_log SET pk = pk`,
		`UPDATE graph._graphs SET owner_role = owner_role`,
		`UPDATE graph._graphs SET projection_mode = projection_mode`,
		`DELETE FROM graph._graphs`,
		`DELETE FROM graph._sync_watermarks`,
		`DELETE FROM graph._projection_heads`,
		`DELETE FROM graph._registered_tables`,
		`UPDATE code_nodes SET name = 'x'`,
		`UPDATE code_nodes SET graph_id = graph_id`,
		`UPDATE code_graphs SET head_commit = NULL`,
		`DELETE FROM code_nodes`,
		`INSERT INTO code_edges (org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path)
		 SELECT org_id, scope_id, graph_id, id, id, 'calls', 'extracted', 1, 'x' FROM code_nodes LIMIT 1`,
		`SELECT count(*) FROM code_repos`,
		`SELECT count(*) FROM code_graph_commits`,
		`SELECT count(*) FROM memories`,
		`SELECT count(*) FROM memory_revisions`,
		`SELECT count(*) FROM scope_members`,
		`SELECT count(*) FROM personal_access_tokens`,
		// Objects in schema graph: refused by the cb_guard_graph_schema_ddl
		// event trigger even though the role holds CREATE there.
		`CREATE FUNCTION graph.traverse(regclass, text) RETURNS integer LANGUAGE sql AS 'SELECT 1'`,
		`CREATE TABLE graph.shadow (id int)`,
		`CREATE VIEW graph._graphs_v AS SELECT 1 AS x`,
	} {
		if _, err := w.db.Graph.Exec(ctx, stmt); err == nil {
			t.Errorf("graph role: %s accepted", strings.Join(strings.Fields(stmt), " "))
		}
	}
	// The event trigger does not get in the way of pgGraph's own DDL: the
	// maintenance call above recreated its sync trigger functions.

	// Similarity edges (migration 00020): the graph role writes that kind
	// and no other, and its deletes reach only that kind.
	if _, err := w.db.Graph.Exec(ctx, `
INSERT INTO code_edges (org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path)
SELECT org_id, scope_id, graph_id, $1, $2, 'semantically_similar_to', 'inferred', 90, 'x' FROM code_nodes WHERE id = $1`,
		g.nodes["a"], g.nodes["b"]); err != nil {
		t.Fatalf("graph role similarity edge: %v", err)
	}
	if _, err := w.db.Graph.Exec(ctx, `
INSERT INTO code_edges (org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path)
SELECT org_id, scope_id, graph_id, $1, $2, 'semantically_similar_to', 'extracted', 90, 'x' FROM code_nodes WHERE id = $1`,
		g.nodes["b"], g.nodes["a"]); err == nil {
		t.Error("graph role wrote an extracted similarity edge")
	}
	tag, err := w.db.Graph.Exec(ctx, `DELETE FROM code_edges WHERE graph_id = $1`, g.graph)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("graph role delete: %d rows, %v", tag.RowsAffected(), err)
	}
	var calls int
	if err := w.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_edges WHERE graph_id = $1 AND kind = 'calls'`, g.graph).Scan(&calls); err != nil || calls != 1 {
		t.Fatalf("calls edges left after the graph role's delete: %d, %v", calls, err)
	}
	if err := w.asApp(w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO code_edges (org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path)
SELECT org_id, scope_id, graph_id, $1, $2, 'semantically_similar_to', 'inferred', 90, 'x' FROM code_nodes WHERE id = $1`,
			g.nodes["a"], g.nodes["b"])
		return err
	}); err == nil {
		t.Error("app role wrote a similarity edge")
	}

	// The other runtime roles cannot run maintenance. The embedding worker
	// reads only node text and graph versions, for symbol embeddings
	// (migration 00014); see TestEmbeddingWorkerCodeGraphAccess.
	if err := w.asApp(w.billingWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT * FROM graph.maintenance()`)
		return err
	}); err == nil {
		t.Error("app role ran graph maintenance")
	}
	if _, err := w.db.Worker.Exec(ctx, `SELECT * FROM graph.maintenance()`); err == nil {
		t.Error("worker role ran graph maintenance")
	}
	for _, stmt := range []string{`SELECT degree FROM code_nodes`, `SELECT head_commit FROM code_graphs`, `UPDATE code_nodes SET degree = 1`} {
		if _, err := w.db.Worker.Exec(ctx, stmt); err == nil {
			t.Errorf("worker: %s accepted", stmt)
		}
	}
}

// TestCodeGraphLayoutBoundaries: a graph's stored layout (migration 00025)
// is read with its graph and written only by the graph role, which cannot
// file it under another scope.
func TestCodeGraphLayoutBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	g := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b")
	billing := w.scopes["acme/platform/billing"]
	payments := w.scopes["acme/platform/payments"]
	ids := []uuid.UUID{g.nodes["a"], g.nodes["b"]}
	n, err := db.New(w.db.Graph).UpsertCodeGraphLayout(ctx, db.UpsertCodeGraphLayoutParams{NodeIds: ids,
		Xs: []float32{1, 2}, Ys: []float32{3, 4}, GraphID: g.graph})
	if err != nil || n != 1 {
		t.Fatalf("graph role stores a layout: %d %v", n, err)
	}
	// An identical layout writes nothing.
	if n, err := db.New(w.db.Graph).UpsertCodeGraphLayout(ctx, db.UpsertCodeGraphLayoutParams{NodeIds: ids,
		Xs: []float32{1, 2}, Ys: []float32{3, 4}, GraphID: g.graph}); err != nil || n != 0 {
		t.Fatalf("unchanged layout rewritten: %d %v", n, err)
	}
	for _, stmt := range []string{
		// Filed under another scope: the foreign key to the graph refuses it.
		`UPDATE code_graph_layouts SET scope_id = '` + payments.ID.String() + `'`,
		`UPDATE code_graph_layouts SET xs = '{1}'`, // arrays of different lengths
	} {
		if _, err := w.db.Graph.Exec(ctx, stmt); err == nil {
			t.Errorf("graph role: %s accepted", stmt)
		}
	}

	visible := func(p memory.Principal) int {
		t.Helper()
		var c int
		if err := w.asApp(p, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM code_graph_layouts`).Scan(&c)
		}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := visible(w.billingWriter); c != 1 {
		t.Errorf("billing writer sees %d layouts, want 1", c)
	}
	for name, p := range map[string]memory.Principal{"sibling project": w.paymentsWriter, "other tenant": w.globexOwner} {
		if c := visible(p); c != 0 {
			t.Errorf("%s sees %d layouts", name, c)
		}
	}
	for _, stmt := range []string{
		`UPDATE code_graph_layouts SET xs = ys`,
		`DELETE FROM code_graph_layouts`,
		`INSERT INTO code_graph_layouts (graph_id, org_id, scope_id, node_ids, xs, ys) VALUES ('` + g.graph.String() + `', '` +
			billing.OrgID.String() + `', '` + billing.ID.String() + `', '{}', '{}', '{}')`,
	} {
		if err := w.asApp(w.billingWriter, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, stmt); return err }); err == nil {
			t.Errorf("app role: %s accepted", stmt)
		}
	}
}
