// Package pgtest runs PostgreSQL for tests, as gitdb's does: one container
// per test package, migrated once into a template database, and a fresh
// database cloned from it for each test.
//
// hagane_app gets LOGIN and the password "test", so tests connect as the
// server does and RLS applies.
//
// HAGANE_TEST_DATABASE_URL, a superuser DSN, uses an existing server
// instead of a container. Without either, tests that need PostgreSQL skip,
// unless CI is set, when they fail.
package pgtest

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	case errors.As(sharedErr, &none) && os.Getenv("CI") == "":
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
		testcontainers.WithCmdArgs("-c", "fsync=off"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).WithStartupTimeout(2*time.Minute)),
	)
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", image, err)
	}
	return ctr, nil
}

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
