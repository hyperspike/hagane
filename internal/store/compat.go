package store

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Migration is what an embedded migration says of itself in its
// `-- hagane:` lines (docs/design/maintenance-and-upgrades.md, part 2):
//
//   - `-- hagane:contract`: it breaks the release before it, so a binary
//     without it may not serve once it is applied;
//   - `-- hagane:offline`: it can't run while the cell serves writes, so an
//     upgrade with it pending needs a maintenance window;
//   - `-- hagane:rewrites <table>`: it rewrites the table, so the
//     pre-flight check reports the table's size.
type Migration struct {
	Version  int64
	Name     string
	Contract bool
	Offline  bool
	Rewrites []string
}

var (
	migrationName = regexp.MustCompile(`^(\d{5})_[a-z0-9_]+\.sql$`)
	annotation    = regexp.MustCompile(`^--\s*hagane:(\S+)\s*(.*)$`)
	tableName     = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
)

// Migrations reads the embedded migrations' annotations, oldest first. An
// annotation it doesn't know is an error, so a typo can't make a contract
// migration look like an expand.
func Migrations() ([]Migration, error) {
	return readMigrations(mustSub(migrations, "migrations"))
}

// ReadMigrations reads the annotations of the migrations in fsys, as
// Migrations does the embedded ones; tests read a set built on them.
func ReadMigrations(fsys fs.FS) ([]Migration, error) { return readMigrations(fsys) }

func readMigrations(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var out []Migration
	for _, e := range entries {
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("store: migration %q is not named NNNNN_name.sql", e.Name())
		}
		v, _ := strconv.ParseInt(m[1], 10, 64)
		mig := Migration{Version: v, Name: e.Name()}
		f, err := fsys.Open(e.Name())
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			a := annotation.FindStringSubmatch(strings.TrimSpace(sc.Text()))
			if a == nil {
				continue
			}
			arg := strings.TrimSpace(a[2])
			switch a[1] {
			case "contract":
				mig.Contract = true
			case "offline":
				mig.Offline = true
			case "rewrites":
				if !tableName.MatchString(arg) {
					err = fmt.Errorf("store: %s: `-- hagane:rewrites` names no table", e.Name())
				}
				mig.Rewrites = append(mig.Rewrites, arg)
			default:
				err = fmt.Errorf("store: %s: unknown annotation `-- hagane:%s`", e.Name(), a[1])
			}
			if (a[1] == "contract" || a[1] == "offline") && arg != "" {
				err = fmt.Errorf("store: %s: `-- hagane:%s` takes nothing after it", e.Name(), a[1])
			}
			if err != nil {
				break
			}
		}
		if err == nil {
			err = sc.Err()
		}
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		out = append(out, mig)
	}
	slices.SortFunc(out, func(a, b Migration) int { return int(a.Version - b.Version) })
	for i := 1; i < len(out); i++ {
		if out[i].Version == out[i-1].Version {
			return nil, fmt.Errorf("store: migrations %s and %s share a number", out[i-1].Name, out[i].Name)
		}
	}
	return out, nil
}

// MigrationFS is the embedded migrations, as goose reads them: for the
// upgrade check's test of an older schema.
func MigrationFS() fs.FS { return mustSub(migrations, "migrations") }

// Latest is the newest embedded migration: the schema this binary is built
// for.
func Latest() int64 {
	ms, err := Migrations()
	if err != nil || len(ms) == 0 {
		panic(fmt.Sprintf("store: the embedded migrations: %v", err))
	}
	return ms[len(ms)-1].Version
}

// minBinary is the newest contract migration at or below version: a binary
// built with fewer migrations than that may not serve the schema.
func minBinary(ms []Migration, version int64) int64 {
	var min int64
	for _, m := range ms {
		if m.Version <= version && m.Contract {
			min = m.Version
		}
	}
	return min
}

var (
	// ErrSchemaBehind is a database without every migration the binary embeds.
	ErrSchemaBehind = errors.New("store: the schema is behind this binary")
	// ErrBinaryTooOld is a database with a contract migration the binary
	// lacks.
	ErrBinaryTooOld = errors.New("store: this binary is too old for the schema")
)

// Schema is the database's: its newest migration applied, and the oldest
// binary that may serve it.
type Schema struct {
	Version, MinBinary int64
}

// ReadSchema reads the schema version as hagane_app (or the migrator).
// Before 00243 there's no way to, and the schema is behind.
func ReadSchema(ctx context.Context, pool *pgxpool.Pool) (Schema, error) {
	var s Schema
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT version, min_binary FROM hagane_schema()`).Scan(&s.Version, &s.MinBinary)
	})
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "42883" { // undefined_function
		return Schema{}, fmt.Errorf("%w: it predates 00243; run `hagane migrate`", ErrSchemaBehind)
	}
	return s, err
}

// CheckSchema is serve's check at startup: the schema has every migration
// this binary embeds (else `hagane migrate` hasn't run), and no contract
// migration it doesn't (else this binary is too old to serve it). A schema
// ahead by expand migrations only passes: that's the old replicas while a
// new release rolls out.
func CheckSchema(ctx context.Context, pool *pgxpool.Pool) (Schema, error) {
	s, err := ReadSchema(ctx, pool)
	if err != nil {
		return s, err
	}
	return s, checkSchema(s, Latest())
}

func checkSchema(s Schema, built int64) error {
	switch {
	case s.Version < built:
		return fmt.Errorf("%w: the database has migrations up to %05d and this binary needs %05d; run `hagane migrate`",
			ErrSchemaBehind, s.Version, built)
	case s.MinBinary > built:
		return fmt.Errorf("%w: migration %05d breaks binaries built before it, and this one has migrations up to %05d; "+
			"run the newer release", ErrBinaryTooOld, s.MinBinary, built)
	}
	return nil
}

// Process is a running process, as it says of itself every HeartbeatEvery.
type Process struct {
	ID                string
	Kind, Host        string
	Release, Revision string
	Schema            int64
	StartedAt, SeenAt time.Time
}

// HeartbeatEvery is how often a process says it's alive.
const HeartbeatEvery = 30 * time.Second

// Heartbeat records p as alive, as hagane_app outside any request.
func Heartbeat(ctx context.Context, pool *pgxpool.Pool, p Process) error {
	// READ WRITE: the one write a process makes during maintenance, so the
	// pre-flight check still sees the fleet (OpenGated).
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadWrite}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT hagane_process_seen($1, $2, $3, $4, $5, $6, $7)`,
			p.ID, p.Kind, p.Host, p.Release, p.Revision, p.Schema, p.StartedAt)
		return err
	})
}

// Gone removes p, as it stops.
func Gone(ctx context.Context, pool *pgxpool.Pool, id string) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadWrite}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT hagane_process_gone($1)`, id)
		return err
	})
}

// Processes lists the processes seen in the last 5 minutes, as the migrator
// (the pre-flight check), oldest release first.
func Processes(ctx context.Context, pool *pgxpool.Pool) ([]Process, error) {
	rows, err := pool.Query(ctx, `SELECT id::text, kind, host, release, revision, schema, started_at, seen_at
		FROM processes WHERE seen_at > now() - interval '5 minutes' ORDER BY schema, started_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Process, error) {
		var p Process
		err := r.Scan(&p.ID, &p.Kind, &p.Host, &p.Release, &p.Revision, &p.Schema, &p.StartedAt, &p.SeenAt)
		return p, err
	})
}
