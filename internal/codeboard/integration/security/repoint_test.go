package security

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// TestReferenceRepointBoundaries: the functions that move Maven uses to
// the artifact that has them (migration 00042) are the reference role's
// alone, and move uses only to nodes of a reference-tier graph, never to
// a tenant's.
func TestReferenceRepointBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	billing := w.newCodeGraph(w.billingWriter, "acme/platform/billing", "billing-svc", "main", "a", "b")
	for _, q := range []string{
		`SELECT * FROM cb_reference_missed('maven')`,
		`SELECT * FROM cb_reference_missed_targets('maven', 'a:b', '1')`,
		`SELECT * FROM cb_reference_siblings('maven', 'a:b', '1')`,
		`SELECT cb_reference_repoint(gen_random_uuid(), 'maven', 'a:b', '1', '{}', '{}')`,
	} {
		if err := w.asApp(w.owner, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, q); return err }); err == nil {
			t.Errorf("app ran %s", q)
		}
	}
	// A tenant graph is no target, even for the reference role.
	_, err := w.db.Reference.Exec(ctx, `SELECT cb_reference_repoint($1, 'maven', 'a:b', '1', ARRAY['x.Y'], ARRAY[$2::uuid])`,
		billing.graph, billing.nodes["a"])
	if err == nil {
		t.Error("uses moved to a tenant's graph")
	}
	if _, err := w.db.Reference.Exec(ctx, `SELECT cb_reference_repoint($1, 'maven', 'a:b', '1', '{}', '{}')`, uuid.New()); err == nil {
		t.Error("uses moved to a graph that does not exist")
	}
	for _, q := range []string{`SELECT * FROM cb_reference_missed('maven')`, `SELECT * FROM cb_reference_siblings('maven', 'a:b', '1')`} {
		if _, err := w.db.Reference.Exec(ctx, q); err != nil {
			t.Errorf("reference role: %s: %v", q, err)
		}
	}
}
