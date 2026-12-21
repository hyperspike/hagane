package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/secrets"
)

// secretStore is the configured secret store, checked: an error when there
// is none, for the commands that must seal.
func secretStore(ctx context.Context) (secrets.Sealer, error) {
	s, err := secrets.FromEnv()
	if err != nil {
		return nil, err
	}
	if _, ok := s.(secrets.None); ok {
		return nil, secrets.ErrNoStore
	}
	if t, ok := s.(*secrets.Transit); ok {
		if err := t.Check(ctx); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// serveSecrets is serve's secret store: None (with a warning) when there is
// none, so a development server still starts; the API then refuses
// secrets rather than keep them in the clear.
func serveSecrets(ctx context.Context) (secrets.Sealer, error) {
	s, err := secrets.FromEnv()
	if err != nil {
		return nil, err
	}
	switch t := s.(type) {
	case secrets.None:
		slog.Warn("no secret store (HAGANE_BAO_ADDR or HAGANE_SECRETS_KEY_FILE): client and stream secrets can't be set")
	case *secrets.Transit:
		if err := t.Check(ctx); err != nil {
			return nil, fmt.Errorf("the secret store: %w", err)
		}
		slog.Info("secret store", "backend", "openbao transit")
	default:
		slog.Warn("secret store is a key file: for development only", "backend", s.Name())
	}
	return s, nil
}

// sealedColumns are the columns that hold sealed secrets.
var sealedColumns = []struct{ table, column string }{
	{"identity_providers", "client_secret"},
	{"audit_streams", "secret"},
}

// secretsCmd is hagane secrets: keygen <file> writes a development key
// file; check says whether the store answers; migrate seals the secrets
// stored before sealing (legacy plaintext), in place.
func secretsCmd(ctx context.Context, args []string) error {
	usage := errors.New("usage: hagane secrets keygen <file> | check | migrate")
	if len(args) == 0 {
		return usage
	}
	switch args[0] {
	case "keygen":
		if len(args) != 2 {
			return usage
		}
		if err := secrets.GenerateKeyFile(args[1]); err != nil {
			return err
		}
		fmt.Printf("Wrote %s. Set HAGANE_SECRETS_KEY_FILE=%s (development only: use OpenBao in production).\n", args[1], args[1])
		return nil
	case "check":
		s, err := secretStore(ctx)
		if err != nil {
			return err
		}
		v, err := s.Seal(ctx, "check", "hagane:check")
		if err == nil {
			_, err = s.Open(ctx, v, "hagane:check")
		}
		if err != nil {
			return err
		}
		fmt.Printf("The secret store (%s) seals and opens.\n", s.Name())
		return nil
	case "migrate":
		if len(args) != 1 {
			return usage
		}
		return secretsMigrate(ctx)
	}
	return usage
}

func secretsMigrate(ctx context.Context) error {
	s, err := secretStore(ctx)
	if err != nil {
		return err
	}
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	for _, c := range sealedColumns {
		n := 0
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT id::text, `+c.column+` FROM `+c.table+
				` WHERE `+c.column+` <> '' AND NOT starts_with(`+c.column+`, $1) FOR UPDATE`, secrets.Prefix)
			if err != nil {
				return err
			}
			type row struct{ id, v string }
			var todo []row
			for rows.Next() {
				var r row
				if err := rows.Scan(&r.id, &r.v); err != nil {
					return err
				}
				todo = append(todo, r)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			for _, r := range todo {
				sealed, err := s.Seal(ctx, r.v, secrets.AAD(c.table, c.column, r.id))
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE `+c.table+` SET `+c.column+` = $2 WHERE id = $1`, r.id, sealed); err != nil {
					return err
				}
				n++
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("%s.%s: %w", c.table, c.column, err)
		}
		fmt.Printf("%s.%s: sealed %d.\n", c.table, c.column, n)
	}
	return nil
}
