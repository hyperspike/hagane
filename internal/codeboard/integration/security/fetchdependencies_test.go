package security

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
)

// TestFetchDependenciesBoundaries: through the app role, only a maintainer
// of the repository's scope (or one cascading onto it) changes whether its
// dependencies are fetched (migration 00047), and only that column: a
// repository's name, scope and organization stay as inserted. The
// reference and worker roles cannot change it at all.
func TestFetchDependenciesBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	g := w.newCodeGraph(w.paymentsWriter, "acme/platform/payments", "payments-api", "main", "a")
	var repo string
	if err := w.db.Admin.QueryRow(ctx, `SELECT repo_id::text FROM code_graphs WHERE id = $1`, g.graph).Scan(&repo); err != nil {
		t.Fatal(err)
	}
	fetching := func() bool {
		t.Helper()
		var on bool
		if err := w.db.Admin.QueryRow(ctx, `SELECT fetch_dependencies FROM code_repos WHERE id = $1`, repo).Scan(&on); err != nil {
			t.Fatal(err)
		}
		return on
	}
	set := func(p memory.Principal, on bool) (int64, error) {
		var n int64
		err := w.asAppCommit(p, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE code_repos SET fetch_dependencies = $1 WHERE id = $2`, on, repo)
			n = tag.RowsAffected()
			return err
		})
		return n, err
	}
	if fetching() {
		t.Fatal("a new repository fetches dependencies")
	}

	// Not a maintainer of the repository's scope: no row to update.
	for name, p := range map[string]memory.Principal{
		"scope writer":           w.paymentsWriter,
		"scope reader":           w.paymentsReader,
		"team reader":            w.teamReader,
		"sibling project writer": w.billingWriter,
		"other tenant":           w.globexOwner,
	} {
		if n, err := set(p, true); err != nil || n != 0 {
			t.Errorf("%s: updated %d rows (%v)", name, n, err)
		}
	}
	if fetching() {
		t.Fatal("a non-maintainer turned fetching on")
	}

	// A maintainer changes the setting, and nothing else.
	if n, err := set(w.paymentsMaint, true); err != nil || n != 1 || !fetching() {
		t.Fatalf("maintainer: updated %d rows (%v)", n, err)
	}
	for col, val := range map[string]any{
		"name":     "renamed",
		"scope_id": g.scope,
		"org_id":   g.scope,
	} {
		err := w.asAppCommit(w.paymentsMaint, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE code_repos SET `+col+` = $1 WHERE id = $2`, val, repo)
			return err
		})
		if err == nil {
			t.Errorf("maintainer updated code_repos.%s", col)
		}
	}

	// The other roles may not change it.
	for name, exec := range map[string]func() error{
		"reference": func() error {
			_, err := w.db.Reference.Exec(ctx, `UPDATE code_repos SET fetch_dependencies = false WHERE id = $1`, repo)
			return err
		},
		"worker": func() error {
			_, err := w.db.Worker.Exec(ctx, `UPDATE code_repos SET fetch_dependencies = false WHERE id = $1`, repo)
			return err
		},
		"graph": func() error {
			_, err := w.db.Graph.Exec(ctx, `UPDATE code_repos SET fetch_dependencies = false WHERE id = $1`, repo)
			return err
		},
	} {
		if err := exec(); err == nil {
			t.Errorf("%s role updated code_repos", name)
		}
	}
	if !fetching() {
		t.Fatal("another role turned fetching off")
	}

	// cb_reference_fetching says only whether any repository fetches,
	// and only the reference role may ask.
	var fetchingAny bool
	if err := w.db.Reference.QueryRow(ctx, `SELECT cb_reference_fetching()`).Scan(&fetchingAny); err != nil || !fetchingAny {
		t.Fatalf("cb_reference_fetching() = %v %v", fetchingAny, err)
	}
	if err := w.asApp(w.paymentsMaint, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT cb_reference_fetching()`).Scan(&fetchingAny)
	}); err == nil {
		t.Error("app role called cb_reference_fetching")
	}
}
