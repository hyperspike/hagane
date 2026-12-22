package postgres_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3/lock"

	"github.com/hyperspike/hagane/internal/codeboard/migrations"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// emptyDB creates a database with no migrations applied, dropped when the test
// ends, and returns its URL. testdb cannot be used: it migrates, and it
// imports this package.
func emptyDB(t *testing.T) string {
	t.Helper()
	admin := os.Getenv("TEST_DATABASE_URL")
	if admin == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL must be set in CI")
		}
		t.Skip("TEST_DATABASE_URL not set; run `make test` to start PostgreSQL")
	}
	ctx := context.Background()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	name := "cb_test_" + hex.EncodeToString(b)
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			_ = c.Close(context.Background())
		}
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func openPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// TestMigrateConcurrent: several processes migrating one empty database at
// once (serve --migrate on each replica) all succeed, and every migration is
// applied exactly once.
func TestMigrateConcurrent(t *testing.T) {
	dsn := emptyDB(t)
	const n = 8
	pools := make([]*pgxpool.Pool, n)
	for i := range pools {
		pools[i] = openPool(t, dsn)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	var wg sync.WaitGroup
	errs := make([]error, n)
	for i, p := range pools {
		wg.Go(func() { errs[i] = postgres.Migrate(ctx, p) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("migrator %d: %v", i, err)
		}
	}

	latest, err := migrations.Latest()
	if err != nil {
		t.Fatal(err)
	}
	var rows, distinct, top int64
	err = pools[0].QueryRow(ctx, `SELECT count(*), count(DISTINCT version_id), coalesce(max(version_id), 0)
		FROM goose_db_version WHERE version_id > 0 AND is_applied`).Scan(&rows, &distinct, &top)
	if err != nil {
		t.Fatal(err)
	}
	if rows != distinct || top != latest {
		t.Errorf("goose_db_version has %d rows for %d versions, latest %d; want one row per version up to %d", rows, distinct, top, latest)
	}
}

// TestMigrateWaitsForLock: while another session holds goose's advisory lock,
// Migrate waits without touching the schema, and proceeds once it is released.
func TestMigrateWaitsForLock(t *testing.T) {
	dsn := emptyDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	holder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close(context.Background()) }()
	if _, err := holder.Exec(ctx, "SELECT pg_advisory_lock($1)", lock.DefaultLockID); err != nil {
		t.Fatal(err)
	}

	pool := openPool(t, dsn)
	done := make(chan error, 1)
	go func() { done <- postgres.Migrate(ctx, pool) }()

	select {
	case err := <-done:
		t.Fatalf("Migrate returned while the lock was held: %v", err)
	case <-time.After(2 * time.Second):
	}
	// goose creates its empty version table before taking the lock (HasPending
	// does not lock, and retries a concurrent create), so look for applied
	// migrations rather than for the table.
	var exists bool
	if err := holder.QueryRow(ctx, "SELECT to_regclass('goose_db_version') IS NOT NULL").Scan(&exists); err != nil {
		t.Fatal(err)
	}
	var applied int64
	if exists {
		if err := holder.QueryRow(ctx, "SELECT count(*) FROM goose_db_version WHERE version_id > 0").Scan(&applied); err != nil {
			t.Fatal(err)
		}
	}
	if applied != 0 {
		t.Fatalf("%d migrations applied while the lock was held", applied)
	}

	if _, err := holder.Exec(ctx, "SELECT pg_advisory_unlock($1)", lock.DefaultLockID); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Migrate after the lock was released: %v", err)
	}
}
