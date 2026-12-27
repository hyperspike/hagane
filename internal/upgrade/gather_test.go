package upgrade_test

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/pgtest"
	"github.com/hyperspike/hagane/internal/upgrade"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

// TestCheckAgainstOlderSchema: this binary's check of a database a few
// migrations behind, as the previous release left it, finds them pending
// with their annotations, and nothing else wrong with the database.
func TestCheckAgainstOlderSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := pgtest.Shared(t).NewDB(t)
	ms, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	const behind = 3
	older := ms[len(ms)-1-behind].Version
	sqldb := stdlib.OpenDBFromPool(d.Super)
	defer sqldb.Close()
	p, err := goose.NewProvider(goose.DialectPostgres, sqldb, store.MigrationFS())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, older); err != nil {
		t.Fatalf("down to %05d: %v", older, err)
	}

	db := upgrade.ReadDatabase(ctx, d.Super, upgrade.Source{Name: "hagane", VersionTable: "goose_db_version",
		Migrations: ms, Extensions: upgrade.This.Extensions["hagane"]})
	if db.Err != nil {
		t.Fatal(db.Err)
	}
	if db.Applied != older || len(db.Pending) != behind || db.Built != ms[len(ms)-1].Version {
		t.Fatalf("applied %05d, %d pending, built %05d", db.Applied, len(db.Pending), db.Built)
	}
	for i, m := range db.Pending {
		if want := ms[len(ms)-behind+i]; m.Name != want.Name || m.Contract != want.Contract || m.Offline != want.Offline {
			t.Errorf("pending %d: %+v, want %+v", i, m, want)
		}
	}
	if db.Postgres < upgrade.This.MinPostgres || len(db.Missing) > 0 || !db.CanMigrate {
		t.Errorf("the test server: %d, missing %v, can migrate %v", db.Postgres, db.Missing, db.CanMigrate)
	}
	if _, err := upgrade.InFlight(ctx, d.Super); err != nil {
		t.Errorf("in flight: %v", err)
	}
	r := upgrade.Check(upgrade.Facts{Release: "dev", Databases: []upgrade.Database{db},
		Backups: upgrade.Backups{Configured: true, Restorable: true}, AllowNoBackup: true,
		Env: upgrade.This.RequiredEnv}, upgrade.This)
	for _, x := range r.Results {
		if x.Status == upgrade.Block {
			t.Errorf("%s blocks: %s", x.Check, x.Detail)
		}
	}

	// Back up to date: nothing pending.
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if db := upgrade.ReadDatabase(ctx, d.Super, upgrade.Source{Name: "hagane", VersionTable: "goose_db_version", Migrations: ms}); db.Err != nil || len(db.Pending) != 0 {
		t.Errorf("after migrating: %v, %d pending", db.Err, len(db.Pending))
	}
}
