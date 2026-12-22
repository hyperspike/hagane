// Package postgres owns database connectivity, migrations and the
// transaction helper. Generated query code lives in the db subpackage.
package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/hyperspike/hagane/internal/codeboard/migrations"
)

// Open connects a pool and verifies the connection.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	return OpenWithTracer(ctx, url, nil)
}

// OpenWithTracer is Open with a query tracer (for example a TxGuard on the
// app pool).
func OpenWithTracer(ctx context.Context, url string, tracer pgx.QueryTracer) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	if tracer != nil {
		cfg.ConnConfig.Tracer = tracer
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping: %w", err)
	}
	return pool, nil
}

// Migrate applies all pending migrations.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()
	return migrateDB(ctx, db)
}

// Waiting for another migrator's lock: polled every second, for up to ten
// minutes, since some migrations rewrite large tables.
const (
	migrationLockPollSeconds = 1
	migrationLockPolls       = 600
)

// migrateDB applies pending migrations while holding goose's session-level
// advisory lock, so migrators racing on one database (serve --migrate on
// several replicas, or beside the migrate Job) apply each migration once: the
// others wait, then find nothing pending. The lock lives on one connection and
// SQL migrations run on that connection, so it is released if the process
// dies. It needs a direct connection, not a transaction-mode pooler; behind
// one, use goose.WithLocker(lock.NewPostgresTableLocker()) instead.
func migrateDB(ctx context.Context, db *sql.DB) error {
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockTimeout(migrationLockPollSeconds, migrationLockPolls))
	if err != nil {
		return fmt.Errorf("goose lock: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS, goose.WithSessionLocker(locker))
	if err != nil {
		return fmt.Errorf("goose: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}
