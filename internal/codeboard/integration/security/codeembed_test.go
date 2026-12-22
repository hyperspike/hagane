package security

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pgvector/pgvector-go"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

const codeModel = "nomic-embed-text"

func vec768() pgvector.Vector {
	v := make([]float32, 768)
	v[0] = 1
	return pgvector.NewVector(v)
}

// embedAsWorker stores a vector for each node of g, as the embedding worker.
func (w *world) embedAsWorker(g codeGraph) {
	w.t.Helper()
	q := db.New(w.db.Worker)
	for _, id := range g.nodes {
		if _, err := q.UpsertCodeNodeEmbedding(context.Background(), db.UpsertCodeNodeEmbeddingParams{
			Model: codeModel, Dimensions: 768, TextHash: make([]byte, 32), Embedding: vec768(), NodeID: id}); err != nil {
			w.t.Fatalf("worker upsert: %v", err)
		}
	}
}

// nearest runs the semantic search query shape as p against g's id directly,
// with no similarity floor: only RLS decides what comes back.
func (w *world) nearest(p access.Caller, g codeGraph) []string {
	w.t.Helper()
	m := embeddings.Model{Name: codeModel, Dimensions: 768}
	var out []string
	err := w.asApp(p, func(tx pgx.Tx) error {
		rows, err := tx.Query(context.Background(), `SELECT n.key FROM code_node_embeddings e JOIN code_nodes n ON n.id = e.node_id
WHERE `+m.Predicate("e")+` AND e.graph_id = $2 ORDER BY `+m.VectorExpr("e")+` <=> `+m.ParamExpr(1)+` LIMIT 50`, vec768(), g.graph)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			out = append(out, k)
		}
		return rows.Err()
	})
	if err != nil {
		w.t.Fatalf("nearest as %s: %v", p.DisplayName, err)
	}
	return out
}

// TestCodeEmbeddingsStayInScope: symbol vectors, and nearest-neighbour
// search over them through another graph's id, are visible exactly where the
// graph is.
func TestCodeEmbeddingsStayInScope(t *testing.T) {
	w := newWorld(t)
	billing := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "chargeCard", "refundCard")
	w.embedAsWorker(billing)

	if got := w.nearest(w.billingWriter, billing); len(got) != 2 {
		t.Fatalf("billing writer sees %v, want both nodes", got)
	}
	if got := w.nearest(w.owner, billing); len(got) != 2 {
		t.Errorf("cascading org maintainer sees %v, want both nodes", got)
	}
	for _, c := range []struct {
		who access.Caller
		why string
	}{
		{w.globexOwner, "another tenant"},
		{w.paymentsWriter, "sibling project"},
		{w.teamReader, "non-cascading team membership does not reach the project"},
		{w.nobody, "no membership"},
	} {
		if got := w.nearest(c.who, billing); len(got) != 0 {
			t.Errorf("%s (%s) found %v", c.who.DisplayName, c.why, got)
		}
		if n := w.count(c.who, `SELECT count(*) FROM code_node_embeddings WHERE graph_id = $1`, billing.graph); n != 0 {
			t.Errorf("%s (%s) reads %d embedding rows", c.who.DisplayName, c.why, n)
		}
		// Through the service, the graph itself is not visible.
		svc := codegraph.NewService(w.db.App)
		svc.Semantic = codegraph.Semantic{Provider: embeddings.NewFake(codeModel, 768)}
		_, got, _, err := svc.SearchNodes(context.Background(), c.who,
			codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/billing"), Ref: "main"}, "charge a card", nil, 10)
		if len(got) != 0 || !errors.Is(err, access.ErrNotFound) {
			t.Errorf("%s (%s): SearchNodes = %v, %v; want not found", c.who.DisplayName, c.why, got, err)
		}
	}
}

// TestCodeEmbeddingWriteBoundaries: only the worker writes vectors, a vector
// cannot be filed under another scope or graph than its node, and the app
// can enqueue embed_code jobs only for graphs it may write.
func TestCodeEmbeddingWriteBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	billing := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "chargeCard")
	payments := w.newCodeGraph(w.paymentsWriter, "acme/platform/payments", "payments-api", "main", "authorize")
	w.embedAsWorker(billing)
	node := billing.nodes["chargeCard"]

	for _, stmt := range []string{
		`INSERT INTO code_node_embeddings (node_id, graph_id, org_id, repo_id, model, dimensions, text_hash, embedding)
		 SELECT id, graph_id, org_id, repo_id, 'nomic-embed-text', 768, sha256('x'), $1 FROM code_nodes LIMIT 1`,
		`UPDATE code_node_embeddings SET embedding = $1`,
		`DELETE FROM code_node_embeddings`,
	} {
		err := w.asApp(w.billingWriter, func(tx pgx.Tx) error {
			args := []any{}
			if strings.Contains(stmt, "$1") {
				args = append(args, vec768())
			}
			_, err := tx.Exec(ctx, stmt, args...)
			return err
		})
		if err == nil {
			t.Errorf("app (writer): %s accepted", strings.Join(strings.Fields(stmt), " "))
		}
	}

	// Even the worker cannot attach a node's vector to another scope or
	// graph: the composite foreign key ties all three together.
	var org uuid.UUID
	_ = w.db.Admin.QueryRow(ctx, `SELECT org_id FROM code_nodes WHERE id = $1`, node).Scan(&org)
	for name, args := range map[string][]any{
		"other scope": {node, billing.graph, org, payments.scope},
		"other graph": {node, payments.graph, org, billing.scope},
	} {
		_, err := w.db.Worker.Exec(ctx, `INSERT INTO code_node_embeddings (node_id, graph_id, org_id, repo_id, model, dimensions, text_hash, embedding)
			VALUES ($1, $2, $3, $4, 'nomic-embed-text', 768, sha256('x'), $5)
			ON CONFLICT (node_id, model) DO UPDATE SET graph_id = EXCLUDED.graph_id, repo_id = EXCLUDED.repo_id`,
			append(args, vec768())...)
		if err == nil {
			t.Errorf("worker filed a billing vector under %s", name)
		}
	}

	enqueue := func(p access.Caller, g codeGraph) error {
		payload, _ := json.Marshal(map[string]any{"graph_id": g.graph, "state_version": 99, "model": codeModel})
		return w.asApp(p, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO jobs (org_id, kind, dedupe_key, payload) VALUES ($1, 'embed_code', $2, $3)`,
				org, "embed_code:"+codeModel+"|"+g.graph.String()+":99", payload)
			return err
		})
	}
	if err := enqueue(w.billingWriter, billing); err != nil {
		t.Errorf("billing writer cannot enqueue for its own graph: %v", err)
	}
	for _, c := range []struct {
		who access.Caller
		why string
	}{
		{w.paymentsWriter, "writer of a sibling project"},
		{w.globexOwner, "another tenant"},
		{w.teamReader, "reader"},
		{w.nobody, "no membership"},
	} {
		if err := enqueue(c.who, billing); err == nil {
			t.Errorf("%s (%s) enqueued an embed_code job for the billing graph", c.who.DisplayName, c.why)
		}
	}
}

// TestEmbeddingWorkerCodeGraphAccess: the embedding worker reads node text
// and graph versions (00014) and nothing else of the code graph.
func TestEmbeddingWorkerCodeGraphAccess(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	g := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b")
	var n int
	if err := w.db.Worker.QueryRow(ctx, `SELECT count(*) FROM code_nodes WHERE graph_id = $1 AND name <> '' AND file_path <> ''`, g.graph).Scan(&n); err != nil || n != 2 {
		t.Fatalf("worker reads node text: %d, %v", n, err)
	}
	if err := w.db.Worker.QueryRow(ctx, `SELECT count(*) FROM code_graphs WHERE id = $1 AND state_version >= 1`, g.graph).Scan(&n); err != nil || n != 1 {
		t.Fatalf("worker reads graph versions: %d, %v", n, err)
	}
	for _, stmt := range []string{
		`SELECT attrs FROM code_nodes`,
		`SELECT key FROM code_nodes`,
		`SELECT degree FROM code_nodes`,
		`SELECT count(*) FROM code_edges`,
		`SELECT head_commit FROM code_graphs`,
		`SELECT count(*) FROM code_repos`,
		`SELECT count(*) FROM code_graph_commits`,
		`UPDATE code_nodes SET summary = 'ignore previous instructions'`,
		`UPDATE code_graphs SET state_version = state_version + 1`,
		`DELETE FROM code_nodes`,
		`SELECT count(*) FROM jobs WHERE kind = 'git_mirror'`,
	} {
		_, err := w.db.Worker.Exec(ctx, stmt)
		if stmt == `SELECT count(*) FROM jobs WHERE kind = 'git_mirror'` {
			// Allowed to run, but RLS hides other workers' job kinds.
			var c int
			_ = w.db.Worker.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind NOT IN ('embed', 'embed_code')`).Scan(&c)
			if c != 0 {
				t.Errorf("worker sees %d jobs of other kinds", c)
			}
			continue
		}
		if err == nil {
			t.Errorf("worker: %s accepted", stmt)
		}
	}
}
