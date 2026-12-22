package security

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/search"
)

func titleParams(query string, scopes []uuid.UUID) db.TrigramTitleCandidatesParams {
	return db.TrigramTitleCandidatesParams{Query: query, MinTermLen: search.MinTrigramTermLen, MinSimilarity: 0,
		ScopeIds: scopes, Statuses: []string{"active"}, Kinds: []string{}, ExcludeIds: []uuid.UUID{}, MaxResults: 100}
}

// titleHits runs the generated trigram title query as p across every scope
// in the database, with no similarity floor, for "decision", which every
// seeded title contains. It returns the matched memory ids, sorted.
func (w *world) titleHits(p memory.Principal) []string {
	w.t.Helper()
	var all []uuid.UUID
	for _, sc := range w.scopes {
		all = append(all, sc.ID)
	}
	var out []string
	err := w.asApp(p, func(tx pgx.Tx) error {
		rows, err := db.New(tx).TrigramTitleCandidates(context.Background(), titleParams("decision", all))
		for _, r := range rows {
			out = append(out, r.ID.String())
		}
		return err
	})
	if err != nil {
		w.t.Fatalf("trigram titles as %s: %v", p.DisplayName, err)
	}
	slices.Sort(out)
	return out
}

// TestTrigramTitleCandidatesFollowRLS: given every scope id in the database
// and no similarity floor, the trigram title query still returns only the
// memories the caller can read (own scope and ancestors). The scope filter
// is a performance prefilter; RLS is what isolates.
func TestTrigramTitleCandidatesFollowRLS(t *testing.T) {
	w := newWorld(t)
	for _, c := range []struct {
		who      memory.Principal
		readable []string
	}{
		{w.billingWriter, []string{"acme", "acme/platform", "acme/platform/billing"}},
		{w.globexOwner, []string{"globex/vault"}},
		{w.nobody, nil},
	} {
		var want []string
		for _, path := range c.readable {
			want = append(want, w.mem[path].ID.String())
		}
		slices.Sort(want)
		if got := w.titleHits(c.who); !slices.Equal(got, want) {
			t.Errorf("%s: trigram title candidates %v, want only the memories of %v", c.who.DisplayName, got, c.readable)
		}
	}
}

// TestTrigramTitlePlanIsBounded: as the app role, word_similarity cannot be
// an index condition (it is not leakproof), so the title query must be
// bounded by the scope_id btree on memories. Fails on a sequential scan.
func TestTrigramTitlePlanIsBounded(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	c := &capture{}
	_, _ = db.New(c).TrigramTitleCandidates(ctx, titleParams("zebracorn rotation", []uuid.UUID{w.scopes["acme/platform/billing"].ID}))
	if c.sql == "" {
		t.Fatal("TrigramTitleCandidates did not issue a query")
	}
	var plan []string
	err := w.asApp(w.billingWriter, func(tx pgx.Tx) error {
		// Tiny test tables: make a sequential scan look expensive so the
		// planner picks the btree whenever it is allowed to.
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
	if strings.Contains(text, "Seq Scan on memories") || !strings.Contains(text, "memories_scope_status_idx") {
		t.Fatalf("TrigramTitleCandidates is not bounded by the scope index:\n%s", text)
	}
}
