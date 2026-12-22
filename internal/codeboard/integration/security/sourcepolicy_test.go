package security

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/migrations"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// TestSourceSettingsBoundaries: source settings change only through a
// maintainer role on the scope itself; a ceiling sits only on an
// organization root and only its maintainers set it; nobody records a
// change in someone else's name; readers see their scope's and ancestors'
// settings, not other projects'.
func TestSourceSettingsBoundaries(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	payments := w.scopes["acme/platform/payments"]
	acme := w.scopes["acme"]
	insert := func(p memory.Principal, sc memory.Scope, col, val string, by uuid.UUID) error {
		return w.asAppCommit(p, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO scope_source_settings (scope_id, org_id, `+col+`, updated_by) VALUES ($1, $2, $3, $4)`,
				sc.ID, sc.OrgID, val, by)
			return err
		})
	}
	if err := insert(w.paymentsMaint, payments, "mode", "off", w.paymentsMaint.ID); err != nil {
		t.Fatalf("maintainer sets its scope's mode: %v", err)
	}
	for name, err := range map[string]error{
		"writer sets a mode":                 insert(w.paymentsWriter, payments, "mode", "full", w.paymentsWriter.ID),
		"maintainer sets an ancestor's mode": insert(w.paymentsMaint, w.scopes["acme/platform"], "mode", "full", w.paymentsMaint.ID),
		"maintainer sets the org ceiling":    insert(w.paymentsMaint, acme, "ceiling", "off", w.paymentsMaint.ID),
		"ceiling below an organization root": insert(w.teamMaintainer, w.scopes["acme/platform"], "ceiling", "off", w.teamMaintainer.ID),
		"change recorded in another's name":  insert(w.teamMaintainer, w.scopes["acme/platform"], "mode", "off", w.owner.ID),
		"another organization's maintainer":  insert(w.globexOwner, payments, "mode", "full", w.globexOwner.ID),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The owner (maintainer of the root, cascading) sets the ceiling.
	if err := insert(w.owner, acme, "ceiling", "index", w.owner.ID); err != nil {
		t.Fatalf("owner sets the ceiling: %v", err)
	}
	count := func(p memory.Principal) int {
		var n int
		if err := w.asApp(p, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM scope_source_settings`).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// A payments reader sees payments' row and acme's (an ancestor); a
	// billing writer sees acme's only.
	if n := count(w.paymentsReader); n != 2 {
		t.Errorf("payments reader sees %d settings, want 2", n)
	}
	if n := count(w.globexOwner); n != 0 {
		t.Errorf("another organization sees %d settings", n)
	}
}

// TestSourceSettingsMigrationStartsExistingOrgsOff: upgrading must not
// start collecting source. An organization that exists when migration
// 00022 runs gets an explicit off; one created afterwards has no setting
// and follows the deployment default.
func TestSourceSettingsMigrationStartsExistingOrgsOff(t *testing.T) {
	admin := os.Getenv("TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	name := "cb_test_" + hex.EncodeToString(b)
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close(ctx)
	t.Cleanup(func() {
		if c, err := pgx.Connect(context.Background(), admin); err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			_ = c.Close(context.Background())
		}
	})
	u, _ := url.Parse(admin)
	u.Path = "/" + name
	pool, err := postgres.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	sqldb := stdlib.OpenDBFromPool(pool)
	defer func() { _ = sqldb.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, sqldb, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 21); err != nil {
		t.Fatalf("migrate to 21: %v", err)
	}
	svc := memory.NewService(pool)
	owner := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO principals (id, kind, display_name) VALUES ($1, 'human', 'Owner')`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateOrganization(ctx, owner, "before", "Before"); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("migrate the rest: %v", err)
	}
	if _, err := svc.CreateOrganization(ctx, owner, "after", "After"); err != nil {
		t.Fatal(err)
	}
	modes := map[string]string{}
	rows, err := pool.Query(ctx, `SELECT s.path, coalesce(ss.mode, '') FROM scopes s
		LEFT JOIN scope_source_settings ss ON ss.scope_id = s.id WHERE s.depth = 0`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p, m string
		if err := rows.Scan(&p, &m); err != nil {
			t.Fatal(err)
		}
		modes[p] = m
	}
	if modes["before"] != "off" || modes["after"] != "" {
		t.Fatalf("modes after migrating: %v", modes)
	}
}
