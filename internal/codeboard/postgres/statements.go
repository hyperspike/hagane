package postgres

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Statements returns the SQL of every sqlc statement this binary sends,
// keyed by sqlc name (docs/decisions/code-lookups.md, phase 0). sqlc keeps
// the texts in unexported constants, so each generated method is called
// once with zero arguments against a DBTX that records the SQL and fails;
// nothing reaches a database.
func Statements() map[string]string {
	rec := &sqlRecorder{}
	q := reflect.ValueOf(db.New(rec))
	ctxType := reflect.TypeFor[context.Context]()
	for i := range q.NumMethod() {
		m := q.Method(i)
		mt := m.Type()
		if mt.NumIn() == 0 || mt.In(0) != ctxType {
			continue // WithTx
		}
		args := []reflect.Value{reflect.ValueOf(context.Background())}
		for j := 1; j < mt.NumIn(); j++ {
			args = append(args, reflect.Zero(mt.In(j)))
		}
		func() {
			defer func() { _ = recover() }() // a method that dereferences a nil argument
			m.Call(args)
		}()
	}
	out := make(map[string]string, len(rec.sql))
	for _, s := range rec.sql {
		if name := sqlcName(s); name != "" {
			out[name] = s
		}
	}
	return out
}

var errRecorded = errors.New("statement recorded, not run")

type sqlRecorder struct{ sql []string }

func (r *sqlRecorder) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	r.sql = append(r.sql, sql)
	return pgconn.CommandTag{}, errRecorded
}

func (r *sqlRecorder) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	r.sql = append(r.sql, sql)
	return nil, errRecorded
}

func (r *sqlRecorder) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	r.sql = append(r.sql, sql)
	return failedRow{}
}

type failedRow struct{}

func (failedRow) Scan(...any) error { return errRecorded }

func sqlcName(sql string) string {
	if rest, ok := strings.CutPrefix(strings.TrimSpace(sql), "-- name: "); ok {
		if f := strings.Fields(rest); len(f) > 0 {
			return f[0]
		}
	}
	return ""
}

var queryIdentifier = regexp.MustCompile(`(?m)^\s*Query Identifier: (-?\d+)`)

// StatementIDs maps the query identifier PostgreSQL computes for each sqlc
// statement (pg_stat_statements.queryid) to its sqlc name. PostgreSQL 18
// drops the leading "-- name:" comment from pg_stat_statements' text, so
// the name cannot be read back from there. EXPLAIN (VERBOSE, GENERIC_PLAN)
// reports the identifier without executing anything or needing parameter
// values; it needs compute_query_id on (it is, with pg_stat_statements
// loaded). failed counts statements PostgreSQL could not plan this way.
func StatementIDs(ctx context.Context, pool *pgxpool.Pool) (ids map[int64]string, failed int, err error) {
	ids = map[int64]string{}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer conn.Release()
	// Keep these EXPLAINs out of the statistics being read (a superuser
	// setting; elsewhere they are recorded, which is harmless).
	if _, err := conn.Exec(ctx, "SET pg_stat_statements.track_utility = off"); err == nil {
		defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), "RESET pg_stat_statements.track_utility") }()
	}
	for name, sql := range Statements() {
		// Sent as is over the simple protocol on the raw connection: pgx
		// would substitute the $n parameters itself, and the extended
		// protocol would bind them; GENERIC_PLAN plans them unbound.
		// EXPLAIN without ANALYZE executes nothing, and each simple query
		// is its own transaction, so a failure leaves nothing behind.
		res, err := conn.Conn().PgConn().Exec(ctx, "EXPLAIN (VERBOSE, GENERIC_PLAN, COSTS OFF) "+sql).ReadAll()
		var plan strings.Builder
		if err == nil {
			for _, r := range res {
				for _, row := range r.Rows {
					if len(row) > 0 {
						plan.Write(row[0])
						plan.WriteByte('\n')
					}
				}
			}
		}
		m := queryIdentifier.FindStringSubmatch(plan.String())
		if err != nil || m == nil {
			failed++
			continue
		}
		id, perr := strconv.ParseInt(m[1], 10, 64)
		if perr != nil {
			failed++
			continue
		}
		ids[id] = name
	}
	return ids, failed, nil
}
