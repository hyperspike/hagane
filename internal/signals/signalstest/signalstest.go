// Package signalstest makes signals databases for tests, on pgtest's server.
package signalstest

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

var seq atomic.Int64

// New makes an empty database on the test server, migrates it as the
// superuser (the migrator) with today's partitions made, and returns a
// store as hagane_app and a superuser pool. Both close, and the database is
// dropped, when the test ends.
func New(t testing.TB) (*signals.Store, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	super, err := url.Parse(pgtest.Shared(t).SuperDSN())
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, super.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	name := fmt.Sprintf("sig%d_%d", os.Getpid(), seq.Add(1))
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if c, err := pgx.Connect(ctx, super.String()); err == nil {
			_, _ = c.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			_ = c.Close(ctx)
		}
	})
	u := *super
	u.Path = "/" + name
	if _, err := signals.Migrate(ctx, u.String()); err != nil {
		t.Fatal(err)
	}
	sp, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("hagane_app", pgtest.Password)
	app, err := pgxpool.New(ctx, u.String())
	if err != nil {
		sp.Close()
		t.Fatal(err)
	}
	// Cleanups run last first: the pools close before the drop.
	t.Cleanup(sp.Close)
	t.Cleanup(app.Close)
	st := &signals.Store{Pool: app}
	if err := st.Maintain(ctx, time.Now(), nil, nil); err != nil {
		t.Fatal(err)
	}
	return st, sp
}
