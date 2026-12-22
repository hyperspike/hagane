package security

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// fuzzyFind runs the generated FuzzyFindCodeNodes as p, with no similarity
// floor, so any node the policy admits is returned.
func (w *world) fuzzyFind(p memory.Principal, g codeGraph, query string) []string {
	w.t.Helper()
	var out []string
	err := w.asApp(p, func(tx pgx.Tx) error {
		rows, err := db.New(tx).FuzzyFindCodeNodes(context.Background(), db.FuzzyFindCodeNodesParams{
			GraphID: g.graph, Query: query, Kinds: []string{}, MinSimilarity: 0, MaxRows: 100})
		for _, r := range rows {
			out = append(out, r.CodeNode.Key)
		}
		return err
	})
	if err != nil {
		w.t.Fatalf("fuzzy find as %s: %v", p.DisplayName, err)
	}
	return out
}

// TestFuzzyFindStaysInScope: trigram search through another principal's
// graph id returns nothing, even for an exact name and with no similarity
// floor. RLS, not the graph_id prefilter, is what isolates it.
func TestFuzzyFindStaysInScope(t *testing.T) {
	w := newWorld(t)
	billing := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "chargeCard", "refundCard")

	if got := w.fuzzyFind(w.billingWriter, billing, "chargeCard"); len(got) != 2 || got[0] != "chargeCard" {
		t.Fatalf("billing writer = %v, want chargeCard first of 2", got)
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
		if got := w.fuzzyFind(c.who, billing, "chargeCard"); len(got) != 0 {
			t.Errorf("%s (%s) found %v", c.who.DisplayName, c.why, got)
		}
	}
}

// capture records the SQL and arguments of the one query it is given, so the
// test can EXPLAIN exactly what sqlc generated.
type capture struct {
	db.DBTX
	sql  string
	args []any
}

func (c *capture) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.sql, c.args = sql, args
	return nil, errCaptured
}

var errCaptured = errors.New("query captured, not run")

// TestFuzzyFindPlanIsBounded: as the app role, word_similarity can never be
// an index condition (it is not leakproof), so the query must be bounded by
// the graph_id btree. A query that loses that prefilter would scan every
// tenant's nodes; this fails if the plan shows a sequential scan.
func TestFuzzyFindPlanIsBounded(t *testing.T) {
	w := newWorld(t)
	billing := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "chargeCard", "refundCard")
	ctx := context.Background()

	c := &capture{}
	_, _ = db.New(c).FuzzyFindCodeNodes(ctx, db.FuzzyFindCodeNodesParams{
		GraphID: billing.graph, Query: "chargeCard", Kinds: []string{}, MinSimilarity: 0.4, MaxRows: 20})
	if c.sql == "" {
		t.Fatal("FuzzyFindCodeNodes did not issue a query")
	}

	var plan []string
	err := w.asApp(w.billingWriter, func(tx pgx.Tx) error {
		// The test graph is tiny, so make a sequential scan look expensive:
		// the planner then picks the btree whenever it is allowed to.
		if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "EXPLAIN (COSTS OFF) "+c.sql, c.args...)
		if err != nil {
			return err
		}
		plan, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(plan, "\n")
	// code_nodes is partitioned (00055): each partition's copy of the index.
	if strings.Contains(text, "Seq Scan on code_nodes") || !strings.Contains(text, "graph_id_lower_idx") {
		t.Fatalf("FuzzyFindCodeNodes is not bounded by the graph_id index:\n%s", text)
	}
}
