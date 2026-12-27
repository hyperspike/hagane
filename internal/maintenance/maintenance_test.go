package maintenance_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

var ctx = context.Background()

func TestState(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	st := maintenance.State{Mode: maintenance.Draining, Reason: "upgrade", DrainUntil: now.Add(5 * time.Minute)}
	if got := st.RetryAfter(now); got != 5*time.Minute {
		t.Errorf("RetryAfter while draining = %s, want the drain", got)
	}
	st.Until = now.Add(3 * time.Hour)
	if got := st.RetryAfter(now); got != time.Hour {
		t.Errorf("RetryAfter = %s, want an hour at most", got)
	}
	if got := (maintenance.State{Mode: maintenance.ReadOnly}).RetryAfter(now); got != time.Minute {
		t.Errorf("RetryAfter with nothing said = %s, want a minute", got)
	}
	if m := st.Message(); !strings.Contains(m, "upgrade") || !strings.Contains(m, "draining") || !strings.Contains(m, "cloning") {
		t.Errorf("Message %q", m)
	}
	if !(maintenance.State{}).Writable() || st.Writable() {
		t.Error("Writable")
	}
	for name, m := range map[string]maintenance.Mode{"audit_anchor": maintenance.Draining, "auto_merge": maintenance.Off} {
		if !maintenance.WorkerMay(name, m) {
			t.Errorf("%s may not run in %s", name, m)
		}
	}
	for name, m := range map[string]maintenance.Mode{"auto_merge": maintenance.Draining, "audit_anchor": maintenance.ReadOnly,
		"backup": maintenance.ReadOnly} {
		if maintenance.WorkerMay(name, m) {
			t.Errorf("%s may run in %s", name, m)
		}
	}
	var nilW *maintenance.Watcher
	if nilW.State().Mode != maintenance.Off {
		t.Error("a nil watcher isn't off")
	}
	if maintenance.New(true).State().Mode != maintenance.ReadOnly {
		t.Error("HAGANE_READ_ONLY isn't read-only")
	}
}

// TestSetAndFollow: the operator's command sets the row and audits it in
// every enterprise; a watcher follows it at once by NOTIFY; draining past
// its deadline is read-only; a 25006 makes a writable process read-only.
func TestSetAndFollow(t *testing.T) {
	t.Parallel()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	w := maintenance.New(false)
	pool, err := store.OpenGated(ctx, d.DSN("hagane_app"), w)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	w.Attach(ctx, pool)
	changes := make(chan maintenance.State, 10)
	w.OnChange(func(s maintenance.State) { changes <- s })
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	go w.Run(rctx)
	if w.State().Mode != maintenance.Off {
		t.Fatalf("starts %s", w.State().Mode)
	}
	wait := func(want maintenance.Mode) {
		t.Helper()
		deadline := time.After(maintenance.Poll - time.Second) // by NOTIFY, not the poll
		for {
			select {
			case s := <-changes:
				if s.Mode == want {
					return
				}
			case <-deadline:
				t.Fatalf("still %s, want %s", w.State().Mode, want)
			}
		}
	}
	now := time.Now()
	if _, err := maintenance.Set(ctx, d.Super, maintenance.Change{Mode: maintenance.Draining}, now); err == nil {
		t.Error("no reason: no error")
	}
	st, err := maintenance.Set(ctx, d.Super, maintenance.Change{Mode: maintenance.Draining, Reason: "upgrade to 0.42",
		Drain: 2 * time.Second, Until: now.Add(time.Hour), By: "ops"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode != maintenance.Draining || st.StartedBy != "ops" || !st.DrainUntil.Equal(now.Add(2*time.Second).Truncate(time.Microsecond).UTC()) {
		t.Fatalf("status %+v", st)
	}
	wait(maintenance.Draining)
	if got := w.State(); got.Reason != "upgrade to 0.42" || got.Source != maintenance.FromOperator {
		t.Errorf("state %+v", got)
	}
	// Writes still work while draining: work already started reports.
	if _, err := pool.Exec(ctx, `SELECT hagane_process_gone(gen_random_uuid())`); err != nil {
		t.Errorf("a write while draining: %v", err)
	}
	// The drain ends by itself; the pool's connections become read-only.
	select {
	case s := <-changes:
		if s.Mode != maintenance.ReadOnly {
			t.Fatalf("after the drain: %s", s.Mode)
		}
	case <-time.After(2*time.Second + maintenance.Poll + time.Second):
		t.Fatal("the drain didn't end")
	}
	_, err = pool.Exec(ctx, `SELECT hagane_process_gone(gen_random_uuid())`)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "25006" {
		t.Errorf("a write while read-only: %v, want 25006", err)
	}
	if !w.Refused(err) || w.State().Source != maintenance.FromOperator {
		t.Errorf("an expected 25006 changed the mode: %+v", w.State())
	}
	if _, err := maintenance.Set(ctx, d.Super, maintenance.Change{Mode: maintenance.Off, By: "ops"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	wait(maintenance.Off)
	if _, err := pool.Exec(ctx, `SELECT hagane_process_gone(gen_random_uuid())`); err != nil {
		t.Errorf("a write after: %v", err)
	}

	var started, ended, enterprises int
	if err := d.Super.QueryRow(ctx, `SELECT count(*) FILTER (WHERE event = 'system.maintenance.started'),
		count(*) FILTER (WHERE event = 'system.maintenance.ended'), (SELECT count(*) FROM enterprises)
		FROM audit_log`).Scan(&started, &ended, &enterprises); err != nil {
		t.Fatal(err)
	}
	if enterprises == 0 || started != enterprises || ended != enterprises {
		t.Errorf("audit: %d started, %d ended, for %d enterprises", started, ended, enterprises)
	}

	// Postgres refusing a write the process thought it could make: read-only
	// for a while.
	w.Refused(&pgconn.PgError{Code: "25006"})
	if s := w.State(); s.Mode != maintenance.ReadOnly || s.Source != maintenance.FromDatabase {
		t.Errorf("after an unexpected 25006: %+v", s)
	}
}
