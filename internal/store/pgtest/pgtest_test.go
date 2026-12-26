package pgtest

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMain(m *testing.M) {
	code := m.Run()
	Close()
	os.Exit(code)
}

// TestPermInputs: a write to a table the perms checks read moves the
// counter, one to another table doesn't, and neither do the checks' own
// passes, so CheckPermsSetsIfChanged runs exactly when it has to.
func TestPermInputs(t *testing.T) {
	t.Parallel()
	db := Shared(t).NewDB(t)
	ctx := context.Background()
	rows, err := db.Super.Query(ctx, `SELECT c.relname FROM pg_trigger g JOIN pg_class c ON c.oid = g.tgrelid
		WHERE g.tgname = 'pgtest_perm_inputs' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	tracked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	// Read by the functions (some only through the functions they call,
	// team_members and idp_group_members only through the view
	// team_membership) and by the checks themselves.
	for _, want := range []string{"repo_grants", "team_members", "idp_group_members", "org_members", "roles", "credentials", "principals", "repos", "projects", "job_tasks"} {
		if !slices.Contains(tracked, want) {
			t.Errorf("%s isn't tracked: %v", want, tracked)
		}
	}
	if slices.Contains(tracked, "audit_log") {
		t.Errorf("audit_log is tracked: %v", tracked)
	}

	n := db.permInputs(t)
	write := func(sql string) {
		t.Helper()
		if _, err := db.Super.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	write(`DELETE FROM audit_log WHERE false`)
	if got := db.permInputs(t); got != n {
		t.Fatalf("audit_log moved the counter: %d, then %d", n, got)
	}
	write(`DELETE FROM repo_grants WHERE false`)
	if got := db.permInputs(t); got == n {
		t.Fatal("repo_grants didn't move the counter")
	}

	db.CheckPermsSetsIfChanged(t)
	n = db.permInputs(t)
	if db.permSeen != n {
		t.Fatalf("checked at %d, counter %d: the checks' own passes moved it", db.permSeen, n)
	}
	db.CheckPermsSetsIfChanged(t) // nothing changed: returns without checking
	write(`UPDATE principals SET display_name = display_name WHERE false`)
	if db.permInputs(t) == db.permSeen {
		t.Fatal("principals didn't move the counter")
	}
}
