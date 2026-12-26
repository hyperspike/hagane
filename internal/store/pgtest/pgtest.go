// Package pgtest runs PostgreSQL for tests, as gitdb's does: one container
// per test package, migrated once into a template database, and a fresh
// database cloned from it for each test.
//
// hagane_app gets LOGIN and the password "test", so tests connect as the
// server does and RLS applies.
//
// HAGANE_TEST_DATABASE_URL, a superuser DSN, uses an existing server
// instead of a container (make test-db starts one that every test binary,
// worktree and session shares). Without either, tests that need PostgreSQL
// skip, unless CI or HAGANE_TEST_REQUIRE_PG is set, when they fail: make
// test sets the latter, so a skip is never cached as a pass.
package pgtest

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
)

// DefaultImage is the PostgreSQL image unless HAGANE_TEST_PG_IMAGE overrides it.
const DefaultImage = "postgres:18-alpine"

// Password is the password of every role in a test server.
const Password = "test"

// Server is a PostgreSQL server holding a migrated template database.
type Server struct {
	ctr      *postgres.PostgresContainer
	base     *url.URL // superuser DSN
	admin    *pgxpool.Pool
	template string
	seq      atomic.Int64
}

var (
	shared    *Server
	sharedErr error
	once      sync.Once
)

// Shared starts (once per test binary) and returns the package's server,
// skipping or failing t when PostgreSQL can't be had. Call Close from
// TestMain to stop the container.
func Shared(t testing.TB) *Server {
	t.Helper()
	once.Do(func() { shared, sharedErr = Start(context.Background()) })
	var none *noServerError
	switch {
	case sharedErr == nil:
	case errors.As(sharedErr, &none) && os.Getenv("CI") == "" && os.Getenv("HAGANE_TEST_REQUIRE_PG") == "":
		t.Skipf("pgtest: no PostgreSQL (%v); set HAGANE_TEST_DATABASE_URL or run Docker", none.err)
	default:
		t.Fatalf("pgtest: %v", sharedErr)
	}
	return shared
}

// noServerError is the one failure that skips: there is no server to use.
// Anything after connecting, such as a migration that fails, fails tests.
type noServerError struct{ err error }

func (e *noServerError) Error() string { return e.err.Error() }

// Close stops the shared server, if one was started.
func Close() {
	if shared != nil {
		shared.Close()
	}
}

// Start connects to HAGANE_TEST_DATABASE_URL or runs a container, then
// migrates a template database and syncs the built-in roles into it.
func Start(ctx context.Context) (_ *Server, err error) {
	s := &Server{}
	defer func() {
		if err != nil {
			s.Close()
		}
	}()
	dsn := os.Getenv("HAGANE_TEST_DATABASE_URL")
	if dsn == "" {
		image := DefaultImage
		if v := os.Getenv("HAGANE_TEST_PG_IMAGE"); v != "" {
			image = v
		}
		if s.ctr, err = runContainer(ctx, image); err != nil {
			return nil, &noServerError{err}
		}
		if dsn, err = s.ctr.ConnectionString(ctx, "sslmode=disable"); err != nil {
			return nil, err
		}
	}
	if s.base, err = url.Parse(dsn); err != nil {
		return nil, err
	}
	if s.admin, err = pgxpool.New(ctx, dsn); err != nil {
		return nil, &noServerError{err}
	}
	if err = s.admin.Ping(ctx); err != nil {
		return nil, &noServerError{err}
	}
	// A shared server may be used by several test binaries at once.
	if s.ctr == nil {
		dropOrphans(ctx, s.admin)
	}
	s.template = fmt.Sprintf("hagane_template_%d_%d", os.Getpid(), time.Now().UnixNano())
	if _, err = s.admin.Exec(ctx, "CREATE DATABASE "+s.template); err != nil {
		return nil, err
	}
	tdsn := s.dsn(s.template, "")
	if _, err = store.Migrate(ctx, tdsn); err != nil {
		return nil, err
	}
	tpool, err := pgxpool.New(ctx, tdsn)
	if err != nil {
		return nil, err
	}
	err = store.SyncBuiltinRoles(ctx, tpool, specmeta.Roles)
	if err == nil {
		err = store.SyncScopes(ctx, tpool, specmeta.Scopes)
	}
	tpool.Close()
	if err != nil {
		return nil, err
	}
	if _, err = s.admin.Exec(ctx, fmt.Sprintf("ALTER ROLE hagane_app LOGIN PASSWORD '%s'", Password)); err != nil {
		return nil, err
	}
	return s, nil
}

func runContainer(ctx context.Context, image string) (ctr *postgres.PostgresContainer, err error) {
	// testcontainers panics when there is no Docker; report it as an error.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("start %s: %v", image, r)
		}
	}()
	ctr, err = postgres.Run(ctx, image,
		postgres.WithDatabase("postgres"),
		postgres.WithUsername("postgres"),
		postgres.WithPassword(Password),
		// Parallel tests each hold pools on a database of their own.
		testcontainers.WithCmdArgs("-c", "fsync=off", "-c", "max_connections=500"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).WithStartupTimeout(2*time.Minute)),
	)
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", image, err)
	}
	return ctr, nil
}

// dropOrphans drops the databases of test binaries on this machine that
// have gone without closing (a timeout, a kill): a shared server would
// otherwise keep every one. Names carry the binary's pid (Start, NewDB).
func dropOrphans(ctx context.Context, admin *pgxpool.Pool) {
	rows, err := admin.Query(ctx, `SELECT datname FROM pg_database WHERE datname ~ '^(hagane_template_|t)[0-9]+_'`)
	if err != nil {
		return
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, name := range names {
		pid, err := strconv.Atoi(orphanPID.FindStringSubmatch(name)[1])
		if err != nil || pid == os.Getpid() || syscall.Kill(pid, 0) == nil || errors.Is(syscall.Kill(pid, 0), syscall.EPERM) {
			continue
		}
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	}
}

var orphanPID = regexp.MustCompile(`^(?:hagane_template_|t)([0-9]+)_`)

// Close drops the template and stops the container, if there is one.
func (s *Server) Close() {
	if s.admin != nil {
		if s.ctr == nil && s.template != "" {
			_, _ = s.admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+s.template+" WITH (FORCE)")
		}
		s.admin.Close()
	}
	if s.ctr != nil {
		_ = testcontainers.TerminateContainer(s.ctr)
	}
}

// SuperDSN is a superuser DSN for the server's postgres database, for
// tools that make databases of their own (gitdbtest).
func (s *Server) SuperDSN() string { return s.dsn("postgres", "") }

// dsn is a DSN for db as user; user "" keeps the superuser.
func (s *Server) dsn(db, user string) string {
	u := *s.base
	u.Path = "/" + db
	if user != "" {
		u.User = url.UserPassword(user, Password)
	}
	return u.String()
}

// DB is a fresh, migrated database for one test.
type DB struct {
	Name   string
	server *Server
	// Super is a superuser pool, which RLS doesn't apply to: tests seed
	// through it.
	Super *pgxpool.Pool
	// App is a pool as hagane_app, as the server connects.
	App *pgxpool.Pool
}

// NewDB clones the template into a new database, dropped when the test ends.
func (s *Server) NewDB(t testing.TB) *DB {
	t.Helper()
	ctx := context.Background()
	name := fmt.Sprintf("t%d_%d_%s", os.Getpid(), s.seq.Add(1), sanitize(t.Name()))
	if _, err := s.admin.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s", name, s.template)); err != nil {
		t.Fatalf("pgtest: create database: %v", err)
	}
	db := &DB{Name: name, server: s}
	db.Super = db.pool(t, "")
	db.App = db.pool(t, "hagane_app")
	t.Cleanup(func() {
		if !t.Failed() {
			db.CheckRepoPermsSet(t)
			db.CheckProjectPermsSet(t)
		}
		db.App.Close()
		db.Super.Close()
		_, _ = s.admin.Exec(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", name))
	})
	return db
}

// DSN is a DSN for this database as user ("" for the superuser).
func (db *DB) DSN(user string) string { return db.server.dsn(db.Name, user) }

func (db *DB) pool(t testing.TB, user string) *pgxpool.Pool {
	t.Helper()
	p, err := store.Open(context.Background(), db.DSN(user))
	if err != nil {
		t.Fatalf("pgtest: connect as %q: %v", user, err)
	}
	return p
}

func sanitize(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if s := b.String(); len(s) <= 40 {
		return s
	}
	return b.String()[:40]
}

// CheckRepoPermsSet checks, as each test ends (and whenever a test calls
// it: the server's harness does after every write), that the set form of the
// permission function (hagane_effective_repos_perms, migration 00079) agrees with
// hagane_effective_repo_perms on every repo, for every caller the test
// made: each credential, each principal without one, anonymous, and a
// credential that doesn't exist. It checks again with every job task
// running (job tokens) and with every principal deleted, each in a
// transaction it rolls back. Every test's state is a case, so the two
// can't drift apart.
func (db *DB) CheckRepoPermsSet(t testing.TB) {
	t.Helper()
	db.checkPermsSet(t, "repo", repoPermsCheck)
}

// CheckProjectPermsSet is CheckRepoPermsSet for projects: the set form
// hagane_effective_projects_perms (00156) against
// hagane_effective_project_perms, for every caller and every project.
func (db *DB) CheckProjectPermsSet(t testing.TB) {
	t.Helper()
	db.checkPermsSet(t, "project", projectPermsCheck)
}

const repoPermsCheck = `
WITH callers AS (
  SELECT row_number() OVER () AS k, x.p, x.c FROM (
    SELECT principal_id AS p, id AS c FROM credentials
    UNION ALL SELECT id, NULL FROM principals
    UNION ALL SELECT NULL, NULL
    UNION ALL SELECT (SELECT min(id::text)::uuid FROM principals), '00000000-0000-4000-8000-00000000dead'::uuid
  ) x
),
half AS (SELECT coalesce(array_agg(id) FILTER (WHERE n % 2 = 0), '{}')::uuid[] AS ids
         FROM (SELECT id, row_number() OVER (ORDER BY id) AS n FROM repos) x),
one AS (SELECT cl.k, r.id AS repo_id, hagane_effective_repo_perms(cl.p, cl.c, r.id) AS perms, r.id = ANY((SELECT ids FROM half)::uuid[]) AS in_half
        FROM callers cl CROSS JOIN repos r),
every AS (SELECT cl.k, x.repo_id, x.perms FROM callers cl CROSS JOIN LATERAL hagane_effective_repos_perms(cl.p, cl.c, NULL) x),
halved AS (SELECT cl.k, x.repo_id, x.perms FROM callers cl CROSS JOIN LATERAL hagane_effective_repos_perms(cl.p, cl.c, (SELECT ids FROM half)) x),
dup AS (SELECT 'all' AS rids, k, repo_id FROM every GROUP BY k, repo_id HAVING count(*) > 1
        UNION ALL SELECT 'half', k, repo_id FROM halved GROUP BY k, repo_id HAVING count(*) > 1)
SELECT cl.p::text, cl.c::text, 'all', coalesce(one.repo_id, every.repo_id)::text, one.perms::text, every.perms::text
FROM one FULL JOIN every ON every.k = one.k AND every.repo_id = one.repo_id
JOIN callers cl ON cl.k = coalesce(one.k, every.k)
WHERE one.perms IS DISTINCT FROM every.perms OR one.k IS NULL OR every.k IS NULL
UNION ALL
SELECT cl.p::text, cl.c::text, 'half', coalesce(one.repo_id, halved.repo_id)::text, one.perms::text, halved.perms::text
FROM (SELECT * FROM one WHERE in_half) one FULL JOIN halved ON halved.k = one.k AND halved.repo_id = one.repo_id
JOIN callers cl ON cl.k = coalesce(one.k, halved.k)
WHERE one.perms IS DISTINCT FROM halved.perms OR one.k IS NULL OR halved.k IS NULL
UNION ALL
SELECT cl.p::text, cl.c::text, dup.rids || ' (twice)', dup.repo_id::text, NULL, NULL FROM dup JOIN callers cl ON cl.k = dup.k
LIMIT 20`

var projectPermsCheck = strings.NewReplacer("hagane_effective_repos_perms", "hagane_effective_projects_perms",
	"hagane_effective_repo_perms", "hagane_effective_project_perms", "repo_id", "project_id", "FROM repos", "FROM projects",
	"CROSS JOIN repos", "CROSS JOIN projects").Replace(repoPermsCheck)

func (db *DB) checkPermsSet(t testing.TB, kind, check string) {
	t.Helper()
	ctx := context.Background()

	for _, pass := range []struct{ name, setup string }{
		{"as the test left it", ""},
		{"with every job task running", `UPDATE job_tasks SET status = 'running' WHERE true`},
		{"with every principal deleted", `UPDATE principals SET deleted_at = now() WHERE deleted_at IS NULL`},
	} {
		tx, err := db.Super.Begin(ctx)
		if err != nil {
			t.Errorf("pgtest: "+kind+" perms check: %v", err)
			return
		}
		if pass.setup != "" {
			if _, err := tx.Exec(ctx, pass.setup); err != nil {
				_ = tx.Rollback(ctx)
				t.Errorf("pgtest: "+kind+" perms check, %s: %v", pass.name, err)
				return
			}
		}
		rows, err := tx.Query(ctx, check)
		if err != nil {
			_ = tx.Rollback(ctx)
			t.Errorf("pgtest: "+kind+" perms check, %s: %v", pass.name, err)
			return
		}
		for rows.Next() {
			var p, c, rids, repo, one, many *string
			if err := rows.Scan(&p, &c, &rids, &repo, &one, &many); err != nil {
				t.Errorf("pgtest: "+kind+" perms check: %v", err)
				break
			}
			t.Errorf("pgtest: hagane_effective_%ss_perms disagrees, %s: principal %s, credential %s, %s %s (ids %s): one %s, many %s",
				kind, pass.name, deref(p), deref(c), kind, deref(repo), deref(rids), deref(one), deref(many))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Errorf("pgtest: "+kind+" perms check, %s: %v", pass.name, err)
		}
		_ = tx.Rollback(ctx)
	}
}

func deref(s *string) string {
	if s == nil {
		return "NULL"
	}
	return *s
}
