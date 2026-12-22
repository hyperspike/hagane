package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/migrations"
)

// ErrSchemaBehind means the database lacks migrations this binary embeds.
var ErrSchemaBehind = errors.New("database schema is behind this binary")

// CheckSchema verifies the database has every migration this binary
// embeds, so a runtime process upgraded without `codeboard migrate` stops at
// startup instead of failing on missing tables later. A database ahead of
// the binary passes: migrations run before a rolling upgrade, so older
// processes keep running against the newer schema for a while.
//
// The check compares version numbers only. A migration edited after a
// database applied it is not detected.
func CheckSchema(ctx context.Context, pool *pgxpool.Pool) error {
	want, err := migrations.Latest()
	if err != nil {
		return err
	}
	have, err := schemaVersion(ctx, pool)
	if err != nil {
		return err
	}
	if have < want {
		return fmt.Errorf("%w: the database has migrations up to %05d and this binary needs %05d; run `codeboard migrate`",
			ErrSchemaBehind, have, want)
	}
	return nil
}

// schemaVersion is the highest applied migration. Runtime roles may read it
// from migration 00027 on; before that, the read is refused, which also
// means the schema is behind.
func schemaVersion(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	// A read-only transaction, so the check passes the app pool's TxGuard.
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var v *int64
	err = tx.QueryRow(ctx, `SELECT max(version_id) FROM goose_db_version WHERE is_applied`).Scan(&v)
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && (pgErr.Code == "42501" || pgErr.Code == "42P01"):
		// insufficient_privilege (before 00027) or undefined_table (never
		// migrated).
		return 0, fmt.Errorf("%w: cannot read the applied migrations (%s); run `codeboard migrate`",
			ErrSchemaBehind, pgErr.Message)
	case errors.Is(err, pgx.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	if v == nil {
		return 0, nil
	}
	return *v, nil
}
