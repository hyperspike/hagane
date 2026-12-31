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
	if err = migrateTemplate(ctx, s.admin, tdsn); err != nil {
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
	if err == nil {
		err = trackPermInputs(ctx, tpool)
	}
	tpool.Close()
	if err != nil {
		return nil, err
	}
	if err = setAppLogin(ctx, s.admin); err != nil {
		return nil, err
	}
	return s, nil
}

// Roles are cluster-wide, so on a shared server every test binary creates
// and alters the same pg_authid rows. Two at once fail: the baseline's
// "IF NOT EXISTS ... CREATE ROLE" races on a new server ("duplicate key
// value violates unique constraint pg_authid_rolname_index", as on every CI
// run), and ALTER ROLE with "tuple concurrently updated". withRoleLock holds
// an advisory lock in the admin database, which they all connect to, so
// they take turns.
func withRoleLock(ctx context.Context, admin *pgxpool.Pool, f func(pgx.Tx) error) error {
	tx, err := admin.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('hagane pgtest app login'))`); err != nil {
		return err
	}
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// migrateTemplate migrates the template database, once per test binary,
// with the role lock held: the baseline creates hagane_app.
func migrateTemplate(ctx context.Context, admin *pgxpool.Pool, dsn string) error {
	return withRoleLock(ctx, admin, func(pgx.Tx) error {
		_, err := store.Migrate(ctx, dsn)
		return err
	})
}

// setAppLogin gives hagane_app its test password.
func setAppLogin(ctx context.Context, admin *pgxpool.Pool) error {
	return withRoleLock(ctx, admin, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, fmt.Sprintf("ALTER ROLE hagane_app LOGIN PASSWORD '%s'", Password))
		return err
	})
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

	permMu   sync.Mutex
	permSeen int64 // pgtest.perm_inputs when the perms checks last ran; -1 never
}

// NewDB clones the template into a new database, dropped when the test ends.
func (s *Server) NewDB(t testing.TB) *DB {
	t.Helper()
	ctx := context.Background()
	name := fmt.Sprintf("t%d_%d_%s", os.Getpid(), s.seq.Add(1), sanitize(t.Name()))
	if _, err := s.admin.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s", name, s.template)); err != nil {
		t.Fatalf("pgtest: create database: %v", err)
	}
	db := &DB{Name: name, server: s, permSeen: -1}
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
	db.checkPermsSet(t, "repo", repoPermsCheck, permPasses)
}

// CheckProjectPermsSet is CheckRepoPermsSet for projects: the set form
// hagane_effective_projects_perms (00156) against
// hagane_effective_project_perms, for every caller and every project.
func (db *DB) CheckProjectPermsSet(t testing.TB) {
	t.Helper()
	db.checkPermsSet(t, "project", projectPermsCheck, permPasses)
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

// CheckPermsSetsIfChanged is CheckRepoPermsSet and CheckProjectPermsSet on
// the state as it is, without the passes with every job task running and
// every principal deleted, unless nothing the checks read has been written
// since they last ran on this database: the same inputs give the same
// answers. The server's harness calls it after every write; most writes
// (comments, audit records, runs) touch none of the inputs. The checks as
// a test ends always run, every pass.
func (db *DB) CheckPermsSetsIfChanged(t testing.TB) {
	t.Helper()
	db.permMu.Lock()
	defer db.permMu.Unlock()
	n := db.permInputs(t)
	if n == db.permSeen {
		return
	}
	// A write after the read above moves the counter again, so the next
	// call checks the state it made.
	db.permSeen = n
	db.checkPermsSet(t, "repo", repoPermsCheck, permPasses[:1])
	db.checkPermsSet(t, "project", projectPermsCheck, permPasses[:1])
}

func (db *DB) permInputs(t testing.TB) int64 {
	t.Helper()
	var n int64
	if err := db.Super.QueryRow(context.Background(),
		`SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM pgtest.perm_inputs`).Scan(&n); err != nil {
		t.Fatalf("pgtest: perms inputs: %v", err)
	}
	return n
}

// permRoots are the functions the perms checks compare. Every table they
// read, directly, through the functions they call or through a view, gets
// a trigger that counts writes (trackPermInputs), and so do the tables the
// checks read themselves.
var permRoots = []string{"hagane_effective_repo_perms", "hagane_effective_repos_perms",
	"hagane_effective_project_perms", "hagane_effective_projects_perms"}

var permCheckTables = []string{"credentials", "principals", "repos", "projects", "job_tasks"}

// trackPermInputs counts, in pgtest.perm_inputs, every statement that writes
// a table the perms checks depend on, in the template and so in every
// database cloned from it. It lives in a schema of its own, apart from
// Hagane's. A table found by name in a function's text that the function
// doesn't really read only costs a check that needn't run.
func trackPermInputs(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, `
CREATE SCHEMA pgtest;
CREATE SEQUENCE pgtest.perm_inputs;
CREATE FUNCTION pgtest.bump_perm_inputs() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
  -- The checks' own passes write in transactions they roll back.
  IF current_setting('pgtest.checking', true) IS DISTINCT FROM 'on' THEN
    PERFORM nextval('pgtest.perm_inputs');
  END IF;
  RETURN NULL;
END $$;`); err != nil {
		return fmt.Errorf("track perms inputs: %w", err)
	}
	rows, err := pool.Query(ctx, `
WITH RECURSIVE fn(oid) AS (
  SELECT oid FROM pg_proc WHERE pronamespace = 'public'::regnamespace AND proname = ANY($1)
  UNION
  SELECT p.oid FROM fn JOIN pg_proc s ON s.oid = fn.oid
  JOIN pg_proc p ON p.pronamespace = 'public'::regnamespace AND s.prosrc ~ ('\m' || p.proname || '\M')
),
src AS (SELECT string_agg(prosrc, ' ') AS s FROM fn JOIN pg_proc USING (oid)),
named AS (
  SELECT c.oid FROM pg_class c, src WHERE c.relnamespace = 'public'::regnamespace
    AND c.relkind IN ('r', 'p', 'v', 'm') AND (src.s ~ ('\m' || c.relname || '\M') OR c.relname = ANY($2))
),
rel(oid) AS (
  SELECT oid FROM named
  UNION
  SELECT d.refobjid FROM rel JOIN pg_rewrite w ON w.ev_class = rel.oid
  JOIN pg_depend d ON d.classid = 'pg_rewrite'::regclass AND d.objid = w.oid AND d.refclassid = 'pg_class'::regclass
)
SELECT DISTINCT c.relname FROM rel JOIN pg_class c ON c.oid = rel.oid
WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')`, permRoots, permCheckTables)
	if err != nil {
		return fmt.Errorf("track perms inputs: %w", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("track perms inputs: %w", err)
	}
	if len(tables) < len(permCheckTables) {
		return fmt.Errorf("track perms inputs: found only %v", tables)
	}
	for _, name := range tables {
		if _, err := pool.Exec(ctx, "CREATE TRIGGER pgtest_perm_inputs AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON public."+
			pgx.Identifier{name}.Sanitize()+" FOR EACH STATEMENT EXECUTE FUNCTION pgtest.bump_perm_inputs()"); err != nil {
			return fmt.Errorf("track perms inputs: %s: %w", name, err)
		}
	}
	return nil
}

// permPasses are the states each check runs in: as the test left it, then
// each in a transaction it rolls back.
var permPasses = []struct{ name, setup string }{
	{"as the test left it", ""},
	{"with every job task running", `UPDATE job_tasks SET status = 'running' WHERE true`},
	{"with every principal deleted", `UPDATE principals SET deleted_at = now() WHERE deleted_at IS NULL`},
}

func (db *DB) checkPermsSet(t testing.TB, kind, check string, passes []struct{ name, setup string }) {
	t.Helper()
	ctx := context.Background()

	for _, pass := range passes {
		tx, err := db.Super.Begin(ctx)
		if err != nil {
			t.Errorf("pgtest: "+kind+" perms check: %v", err)
			return
		}
		if _, err := tx.Exec(ctx, `SET LOCAL pgtest.checking = 'on'`); err != nil {
			_ = tx.Rollback(ctx)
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
