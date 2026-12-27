package upgrade

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/store"
)

var gooseName = regexp.MustCompile(`^(\d+)_[^/]*\.sql$`)

// Unannotated are a database's embedded migrations that carry no
// `-- hagane:` lines (the signals' and the graph's), each taken as online.
func Unannotated(fsys fs.FS) ([]store.Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var out []store.Migration
	for _, e := range entries {
		m := gooseName.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		v, _ := strconv.ParseInt(m[1], 10, 64)
		out = append(out, store.Migration{Version: v, Name: e.Name()})
	}
	slices.SortFunc(out, func(a, b store.Migration) int { return int(a.Version - b.Version) })
	return out, nil
}

// Source is a database to read: its embedded migrations and goose's
// version table, and the extensions its migrations create.
type Source struct {
	Name         string
	VersionTable string
	Migrations   []store.Migration
	Extensions   []string
}

// ReadDatabase reads what the check needs of src's database through pool,
// connected as its migrator. It only reads.
func ReadDatabase(ctx context.Context, pool *pgxpool.Pool, src Source) Database {
	d := Database{Name: src.Name, Configured: true}
	if len(src.Migrations) > 0 {
		d.Built = src.Migrations[len(src.Migrations)-1].Version
	}
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		if d.Applied, err = applied(ctx, tx, src.VersionTable); err != nil {
			return err
		}
		for _, m := range src.Migrations {
			if m.Version > d.Applied {
				d.Pending = append(d.Pending, m)
			}
		}
		if err := tx.QueryRow(ctx, `SELECT current_setting('server_version_num')::int,
			has_schema_privilege(current_user, 'public', 'CREATE')`).Scan(&d.Postgres, &d.CanMigrate); err != nil {
			return err
		}
		for _, e := range src.Extensions {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = $1)`, e).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				d.Missing = append(d.Missing, e)
			}
		}
		rows, err := tx.Query(ctx, `SELECT pid, coalesce(nullif(application_name, ''), usename::text, ''), state,
			extract(epoch FROM now() - xact_start)::bigint
			FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid() AND backend_type = 'client backend'
			  AND xact_start < now() - interval '1 minute'
			ORDER BY xact_start`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var pid int
			var who, state string
			var secs int64
			if err := rows.Scan(&pid, &who, &state, &secs); err != nil {
				return err
			}
			d.LongTransactions = append(d.LongTransactions, fmt.Sprintf("pid %d (%s): %s for %s", pid, who, state, time.Duration(secs)*time.Second))
		}
		if err := rows.Err(); err != nil {
			return err
		}
		var lag float64
		// Needs pg_monitor's view of the standbys; without it, none.
		_ = tx.QueryRow(ctx, `SELECT coalesce(max(extract(epoch FROM replay_lag)), 0)::float8 FROM pg_stat_replication`).Scan(&lag)
		d.StandbyLag = time.Duration(lag * float64(time.Second))
		for _, m := range d.Pending {
			for _, t := range m.Rewrites {
				var n *int64
				if err := tx.QueryRow(ctx, `SELECT pg_total_relation_size(to_regclass($1))`, t).Scan(&n); err != nil {
					return err
				}
				if n != nil {
					if d.TableBytes == nil {
						d.TableBytes = map[string]int64{}
					}
					d.TableBytes[t] = *n
				}
			}
		}
		return nil
	})
	d.Err = err
	return d
}

// applied is the newest migration goose's table says is applied; 0 when
// there's no table yet.
func applied(ctx context.Context, tx pgx.Tx, table string) (int64, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
		return 0, err
	}
	if !exists {
		return 0, nil
	}
	var v int64
	err := tx.QueryRow(ctx, `SELECT coalesce(max(version_id), 0) FROM `+pgx.Identifier{table}.Sanitize()+` WHERE is_applied`).Scan(&v)
	return v, err
}

// InFlight counts the long work running in Hagane's database: imports,
// graph builds and org exports.
func InFlight(ctx context.Context, pool *pgxpool.Pool) (map[string]int, error) {
	out := map[string]int{}
	for kind, q := range map[string]string{
		"imports":      `SELECT count(*) FROM imports WHERE state IN ('planning', 'importing')`,
		"graph builds": `SELECT count(*) FROM graph_builds WHERE leased_until > now()`,
		"org exports":  `SELECT count(*) FROM org_exports WHERE state = 'running'`,
	} {
		var n int
		err := pool.QueryRow(ctx, q).Scan(&n)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && (pe.Code == "42P01" || pe.Code == "42703") {
			continue // a schema before the table: nothing of it runs
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", kind, err)
		}
		out[kind] = n
	}
	return out, nil
}
