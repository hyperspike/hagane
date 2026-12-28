// Package store is Hagane's PostgreSQL store: goose migrations, sqlc
// queries (internal/store/db) and the request transaction that row-level
// security keys on.
//
// Two roles matter. The migrator owns the schema and runs Migrate and
// SyncBuiltinRoles. The server connects as hagane_app, which owns nothing,
// so RLS applies to every query it makes.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/tracing"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrate applies every pending migration as the connecting role, which
// becomes the owner of what it creates. It returns the schema version. Two
// at once (two Helm hooks, or serve -fixture beside a job) take turns on a
// session advisory lock. After them it records the oldest binary the schema
// admits (schema_compat.min_binary, 00243).
func Migrate(ctx context.Context, dsn string) (int64, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return 0, err
	}
	sqldb := stdlib.OpenDB(*cfg)
	defer sqldb.Close()
	// Waits up to 10 minutes for another migrate to finish.
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockTimeout(2, 300))
	if err != nil {
		return 0, err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, sqldb, mustSub(migrations, "migrations"), goose.WithSessionLocker(locker))
	if err != nil {
		return 0, err
	}
	if _, err := p.Up(ctx); err != nil {
		return 0, fmt.Errorf("store: migrate: %w", err)
	}
	v, err := p.GetDBVersion(ctx)
	if err != nil {
		return 0, err
	}
	ms, err := Migrations()
	if err != nil {
		return 0, err
	}
	if _, err := sqldb.ExecContext(ctx, `UPDATE schema_compat SET min_binary = greatest(min_binary, $1), updated_at = now()`,
		minBinary(ms, v)); err != nil {
		return 0, fmt.Errorf("store: migrate: schema_compat: %w", err)
	}
	return v, nil
}

// Role is a built-in role as the spec defines it: a level (repo or org), a
// name and its flattened permissions.
type Role struct {
	Level, Name string
	Permissions []string
}

// orgRepoRoles says which repo role an org role carries on every repo of
// the org. permissions.yaml has no field for it yet, so it is here.
var orgRepoRoles = map[string]string{"owner": "admin"}

// SyncScopes makes token_scopes the spec's scopes, keyed by name with
// their permissions (specmeta.Scopes), so a token policy can expand them.
// It runs as the migrator, after Migrate.
func SyncScopes(ctx context.Context, pool *pgxpool.Pool, scopes map[string][]string) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		names := make([]string, 0, len(scopes))
		for n, perms := range scopes {
			names = append(names, n)
			if _, err := tx.Exec(ctx, `INSERT INTO token_scopes (name, permissions) VALUES ($1, $2)
				ON CONFLICT (name) DO UPDATE SET permissions = excluded.permissions`, n, perms); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `DELETE FROM token_scopes WHERE NOT name = ANY($1)`, names)
		return err
	})
}

// SyncBuiltinRoles makes the built-in roles (enterprise_id NULL) match the
// spec's, in one transaction: creating, updating and removing permissions.
// It runs as the migrator, after Migrate. roles is keyed "level/name", as
// specmeta.Roles is.
func SyncBuiltinRoles(ctx context.Context, pool *pgxpool.Pool, roles map[string][]string) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		ids := map[string]string{}
		keys := make([]string, 0, len(roles))
		for k := range roles {
			keys = append(keys, k)
		}
		slices.Sort(keys) // repo/* before org/* doesn't matter: repo_role_id is set below
		for _, key := range keys {
			level, name, ok := strings.Cut(key, "/")
			if !ok {
				return fmt.Errorf("store: role %q is not level/name", key)
			}
			var id string
			err := tx.QueryRow(ctx, `INSERT INTO roles (level, name) VALUES ($1, $2)
				ON CONFLICT (coalesce(enterprise_id, '00000000-0000-0000-0000-000000000000'), level, name)
				DO UPDATE SET level = excluded.level RETURNING id`, level, name).Scan(&id)
			if err != nil {
				return err
			}
			ids[key] = id
			if _, err := tx.Exec(ctx, `DELETE FROM role_permissions WHERE role_id = $1 AND NOT permission = ANY($2)`,
				id, roles[key]); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO role_permissions (role_id, permission)
				SELECT $1, unnest($2::text[]) ON CONFLICT DO NOTHING`, id, roles[key]); err != nil {
				return err
			}
		}
		for key, id := range ids {
			level, name, _ := strings.Cut(key, "/")
			var repoRole any
			if level == "org" && orgRepoRoles[name] != "" {
				r, ok := ids["repo/"+orgRepoRoles[name]]
				if !ok {
					return fmt.Errorf("store: org role %s carries unknown repo role %s", name, orgRepoRoles[name])
				}
				repoRole = r
			}
			if _, err := tx.Exec(ctx, `UPDATE roles SET repo_role_id = $2 WHERE id = $1`, id, repoRole); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetEnterpriseOwner makes a live user of the enterprise one of its owners
// (the built-in enterprise role owner), or no longer one, and audits it.
// It runs as the schema owner: the API has no way to make the first one.
func SetEnterpriseOwner(ctx context.Context, pool *pgxpool.Pool, enterprise, login string, owner bool, at time.Time) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var eid, pid string
		err := tx.QueryRow(ctx, `SELECT e.id, p.id FROM enterprises e
			JOIN principals p ON p.enterprise_id = e.id AND lower(p.login) = lower($2) AND p.kind = 'user' AND p.deleted_at IS NULL
			WHERE lower(e.slug) = lower($1)`, enterprise, login).Scan(&eid, &pid)
		if NotFound(err) {
			return fmt.Errorf("store: enterprise %q has no user %q", enterprise, login)
		}
		if err != nil {
			return err
		}
		event := "enterprise.owner.added"
		if owner {
			_, err = tx.Exec(ctx, `INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
				SELECT $1, $2, id FROM roles WHERE enterprise_id IS NULL AND level = 'enterprise' AND name = 'owner'
				ON CONFLICT (enterprise_id, principal_id) DO UPDATE SET role_id = EXCLUDED.role_id`, eid, pid)
		} else {
			event = "enterprise.owner.removed"
			_, err = tx.Exec(ctx, `DELETE FROM enterprise_members WHERE enterprise_id = $1 AND principal_id = $2`, eid, pid)
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, at, event, operation, actor_kind, resource, detail)
			VALUES ($1, $2, $3, 'cli', 'operator', 'principal:' || $4, jsonb_build_object('login', $5::text))`, eid, at, event, pid, login)
		return err
	})
}

// ResetPasskeys removes all of a person's passkeys, as the schema owner
// (`hagane passkeys reset`): for the only owner of an enterprise who lost
// theirs, whom no other owner can reset. It's audited, and they're told.
// It returns how many there were.
func ResetPasskeys(ctx context.Context, pool *pgxpool.Pool, enterprise, login string, at time.Time) (int64, error) {
	var n int64
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var eid, pid string
		err := tx.QueryRow(ctx, `SELECT e.id, p.id FROM enterprises e
			JOIN principals p ON p.enterprise_id = e.id AND lower(p.login) = lower($2) AND p.kind = 'user' AND p.deleted_at IS NULL
			WHERE lower(e.slug) = lower($1)`, enterprise, login).Scan(&eid, &pid)
		if NotFound(err) {
			return fmt.Errorf("store: enterprise %q has no user %q", enterprise, login)
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM passkeys WHERE principal_id = $1`, pid)
		if err != nil {
			return err
		}
		n = tag.RowsAffected()
		if _, err := tx.Exec(ctx, `INSERT INTO security_notices (principal_id, reason, passkey_event, actor_login, at, email)
			VALUES ($1, 'passkey', 'reset', 'hagane', $2, 'due')`, pid, at); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, at, event, operation, actor_kind, resource, detail)
			VALUES ($1, $2, 'passkey.reset', 'cli', 'operator', 'principal:' || $3, jsonb_build_object('login', $4::text, 'removed', $5::bigint))`,
			eid, at, pid, login, n)
		return err
	})
	return n, err
}

// Open opens a pool that scans timestamptz as UTC (pgx's default is the
// process's local zone, which would leak into API responses).
func Open(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	return OpenGated(ctx, dsn, nil)
}

// ReadOnlyGate says whether the database should be written at all, and a
// generation that changes when the answer may have (maintenance.Watcher).
type ReadOnlyGate interface {
	ReadOnly() (bool, uint64)
}

// OpenGated is Open, with every connection's transactions read-only by
// default while gate says so (docs/design/maintenance-and-upgrades.md,
// part 1): a write that every other check missed fails with 25006 rather
// than writing during maintenance. A transaction begun READ WRITE still
// may: only the process's heartbeat does. A connection is brought up to
// date as it's taken from the pool, and only when the answer changed.
func OpenGated(ctx context.Context, dsn string, gate ReadOnlyGate) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Tracer = tracing.Queries
	cfg.AfterConnect = func(_ context.Context, c *pgx.Conn) error {
		c.TypeMap().RegisterType(&pgtype.Type{Name: "timestamptz", OID: pgtype.TimestamptzOID,
			Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC}})
		return nil
	}
	if gate != nil {
		var applied sync.Map // *pgx.Conn → the generation it was set for
		cfg.PrepareConn = func(ctx context.Context, c *pgx.Conn) (bool, error) {
			ro, gen := gate.ReadOnly()
			if g, ok := applied.Load(c); ok && g.(uint64) == gen {
				return true, nil
			}
			v := "off"
			if ro {
				v = "on"
			}
			if _, err := c.Exec(ctx, `SELECT set_config('default_transaction_read_only', $1, false)`, v); err != nil {
				return false, err // the pool drops it and dials another
			}
			applied.Store(c, gen)
			return true, nil
		}
		cfg.BeforeClose = func(c *pgx.Conn) { applied.Delete(c) }
	}
	return pgxpool.NewWithConfig(ctx, cfg)
}

// Store is the server's handle: a pool connected as hagane_app.
type Store struct {
	Pool *pgxpool.Pool
}

// Caller is who a request runs as, for RLS. Zero values are anonymous.
type Caller struct {
	PrincipalID  string
	CredentialID string
	// ClientIP is the request's address, for IP allowlists (00117); empty
	// for work that isn't a request.
	ClientIP string
	// SessionProvider is the identity provider a session made during a
	// maintenance window signed in through (internal/window): such a
	// session has no credentials row yet for the SSO rule to read (00245).
	SessionProvider string
}

// Tx begins the request transaction and sets the caller for RLS. Read-only
// transactions are for GET and HEAD.
func (s *Store) Tx(ctx context.Context, c Caller, readOnly bool) (pgx.Tx, *db.Queries, error) {
	opts := pgx.TxOptions{}
	if readOnly {
		opts.AccessMode = pgx.ReadOnly
	}
	tx, err := s.Pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('hagane.principal_id', $1, true), set_config('hagane.credential_id', $2, true),
		set_config('hagane.client_ip', $3, true), set_config('hagane.session_provider', $4, true)`,
		c.PrincipalID, c.CredentialID, c.ClientIP, c.SessionProvider); err != nil {
		_ = tx.Rollback(ctx)
		return nil, nil, err
	}
	return tx, db.New(tx), nil
}

// Queries runs outside a request transaction, for lookups made through
// SECURITY DEFINER functions (authentication).
func (s *Store) Queries() *db.Queries { return db.New(s.Pool) }

// IsUniqueViolation says err is a unique constraint violation, optionally on
// the named constraint or index.
func IsUniqueViolation(err error, constraint string) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505" && (constraint == "" || pe.ConstraintName == constraint)
}

// IsCode says err is a PostgreSQL error with the SQLSTATE code.
func IsCode(err error, code string) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == code
}

// IsConstraint says err is a PostgreSQL error naming the constraint.
func IsConstraint(err error, constraint string) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.ConstraintName == constraint
}

// NotFound says err is a query that returned no row.
func NotFound(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func mustSub(f embed.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// NewestMigration is the newest migration this binary carries, for
// support bundles and the upgrade check.
func NewestMigration() int64 {
	var n int64
	entries, _ := migrations.ReadDir("migrations")
	for _, e := range entries {
		var v int64
		if _, err := fmt.Sscanf(e.Name(), "%d_", &v); err == nil && v > n {
			n = v
		}
	}
	return n
}
