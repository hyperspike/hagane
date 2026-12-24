package signals_test

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

var ctx = context.Background()
var seq atomic.Int64

// fresh makes an empty database on the test server, migrates it as the
// superuser (the migrator), and returns a pool as hagane_app and a
// superuser pool.
func fresh(t *testing.T) (*signals.Store, *pgxpool.Pool) {
	t.Helper()
	srv := pgtest.Shared(t)
	super, err := url.Parse(srv.SuperDSN())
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
		c, err := pgx.Connect(ctx, super.String())
		if err == nil {
			_, _ = c.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			_ = c.Close(ctx)
		}
	})
	u := *super
	u.Path = "/" + name
	if _, err := signals.Migrate(ctx, u.String()); err != nil {
		t.Fatal(err)
	}
	// Twice: a second migrator finds nothing to do.
	if _, err := signals.Migrate(ctx, u.String()); err != nil {
		t.Fatal(err)
	}
	sp, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sp.Close)
	u.User = url.UserPassword("hagane_app", pgtest.Password)
	app, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	return &signals.Store{Pool: app}, sp
}

func ptr(u uuid.UUID) *uuid.UUID { return &u }

func TestInsertListAndIsolation(t *testing.T) {
	st, _ := fresh(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := st.Maintain(ctx, now, nil, nil); err != nil {
		t.Fatal(err)
	}
	e1, e2, org, who := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	batch := []signals.Signal{
		{At: now.Add(-time.Minute), EnterpriseID: e1, OrgID: ptr(org), Class: signals.GitAccess, PrincipalID: ptr(who),
			PrincipalKind: "user", SourceIP: "203.0.113.7", Detail: map[string]any{"kind": "clone", "repo": "acme/x"}},
		{At: now, EnterpriseID: e1, Class: signals.GitRefused, Outcome: signals.Refused, Detail: map[string]any{"reason": "forbidden"}},
		{At: now, EnterpriseID: e2, Class: signals.GitAccess},
	}
	if err := st.Insert(ctx, batch); err != nil {
		t.Fatal(err)
	}
	got, err := st.List(ctx, signals.Query{EnterpriseID: e1})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Class != signals.GitRefused || got[1].Detail["kind"] != "clone" || got[1].SourceIP != "203.0.113.7" {
		t.Fatalf("enterprise 1: %+v", got)
	}
	if got[1].Outcome != signals.Allowed {
		t.Fatalf("default outcome: %q", got[1].Outcome)
	}
	byOrg, err := st.List(ctx, signals.Query{EnterpriseID: e1, OrgID: ptr(org)})
	if err != nil || len(byOrg) != 1 {
		t.Fatalf("org filter: %v %+v", err, byOrg)
	}
	refused, err := st.List(ctx, signals.Query{EnterpriseID: e1, Outcome: signals.Refused, Classes: []string{signals.GitRefused}})
	if err != nil || len(refused) != 1 {
		t.Fatalf("outcome filter: %v %+v", err, refused)
	}
	// Paging: the cursor is (at, id).
	page, err := st.List(ctx, signals.Query{EnterpriseID: e1, Limit: 1})
	if err != nil || len(page) != 1 {
		t.Fatal(err, page)
	}
	next, err := st.List(ctx, signals.Query{EnterpriseID: e1, Limit: 1, BeforeAt: page[0].At, BeforeID: page[0].ID})
	if err != nil || len(next) != 1 || next[0].ID == page[0].ID {
		t.Fatalf("next page: %v %+v", err, next)
	}

	// Row-level security: a transaction that names no enterprise sees
	// nothing, and hagane_app can't update or delete.
	var n int
	if err := st.Pool.QueryRow(ctx, `SELECT count(*) FROM signals`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("unscoped read saw %d rows (%v)", n, err)
	}
	if _, err := st.Pool.Exec(ctx, `DELETE FROM signals`); err == nil {
		t.Fatal("hagane_app deleted signals")
	}
	if _, err := st.Pool.Exec(ctx, `UPDATE signals SET class = 'x.y'`); err == nil {
		t.Fatal("hagane_app updated signals")
	}
}

func TestDigestAndVerify(t *testing.T) {
	st, super := fresh(t)
	hour := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	if err := st.Maintain(ctx, hour, nil, nil); err != nil {
		t.Fatal(err)
	}
	e1, e2 := uuid.New(), uuid.New()
	var batch []signals.Signal
	for i := range 5 {
		batch = append(batch, signals.Signal{At: hour.Add(time.Duration(i) * time.Minute), EnterpriseID: e1, Class: signals.GitAccess})
	}
	batch = append(batch, signals.Signal{At: hour.Add(time.Minute), EnterpriseID: e1, Class: signals.LFSDownload},
		signals.Signal{At: hour.Add(2 * time.Minute), EnterpriseID: e2, Class: signals.RegistryPull},
		signals.Signal{At: hour.Add(time.Hour), EnterpriseID: e1, Class: signals.GitAccess}) // the next hour
	if err := st.Insert(ctx, batch); err != nil {
		t.Fatal(err)
	}
	ds, err := st.Digests(ctx, hour, hour.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 2 {
		t.Fatalf("digests: %+v", ds)
	}
	var d1 signals.Digest
	for _, d := range ds {
		if d.EnterpriseID == e1 {
			d1 = d
		}
	}
	if d1.Rows != 6 || d1.Classes[signals.GitAccess] != 5 || d1.Classes[signals.LFSDownload] != 1 || len(d1.SHA256) != 64 {
		t.Fatalf("enterprise 1's digest: %+v", d1)
	}
	v, err := st.Verify(ctx, e1, hour, hour.Add(time.Hour))
	if err != nil || v.SHA256 != d1.SHA256 || v.Rows != 6 {
		t.Fatalf("verify: %v %+v, want %s", err, v, d1.SHA256)
	}
	// Tampering, as the owner could: the digest no longer matches.
	if _, err := super.Exec(ctx, `UPDATE signals SET source_ip = '198.51.100.1'
		WHERE id = (SELECT min(id) FROM signals WHERE enterprise_id = $1)`, e1); err != nil {
		t.Fatal(err)
	}
	v, err = st.Verify(ctx, e1, hour, hour.Add(time.Hour))
	if err != nil || v.SHA256 == d1.SHA256 {
		t.Fatalf("tampering went unseen: %v %+v", err, v)
	}
}

func TestMaintainRetention(t *testing.T) {
	st, super := fresh(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -40)
	// Partitions for the old days, as the job would have made then.
	if err := st.Maintain(ctx, old, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.Maintain(ctx, now, nil, nil); err != nil {
		t.Fatal(err)
	}
	keep, short, held := uuid.New(), uuid.New(), uuid.New()
	var batch []signals.Signal
	for _, e := range []uuid.UUID{keep, short, held} {
		batch = append(batch, signals.Signal{At: old, EnterpriseID: e, Class: signals.GitAccess},
			signals.Signal{At: now.AddDate(0, 0, -10), EnterpriseID: e, Class: signals.GitAccess},
			signals.Signal{At: now, EnterpriseID: e, Class: signals.GitAccess})
	}
	if err := st.Insert(ctx, batch); err != nil {
		t.Fatal(err)
	}
	count := func(e uuid.UUID) int {
		var n int
		if err := super.QueryRow(ctx, `SELECT count(*) FROM signals WHERE enterprise_id = $1`, e).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// keep: 90 days; short: 30 days; held: under a legal hold. With a hold
	// no partition is dropped, and the others are deleted by enterprise.
	ret := map[uuid.UUID]int{keep: 90, short: 30, held: 30}
	if err := st.Maintain(ctx, now, ret, map[uuid.UUID]bool{held: true}); err != nil {
		t.Fatal(err)
	}
	if count(keep) != 3 || count(short) != 2 || count(held) != 3 {
		t.Fatalf("with a hold: keep %d short %d held %d", count(keep), count(short), count(held))
	}
	// Without the hold, 30 days everywhere drops the old day's partition.
	if err := st.Maintain(ctx, now, map[uuid.UUID]int{keep: 30, short: 30, held: 30}, nil); err != nil {
		t.Fatal(err)
	}
	if count(keep) != 2 || count(held) != 2 {
		t.Fatalf("without: keep %d held %d", count(keep), count(held))
	}
	var parts int
	if err := super.QueryRow(ctx, `SELECT count(*) FROM pg_inherits WHERE inhparent = 'signals'::regclass
		AND inhrelid::regclass::text = 'signals_' || to_char($1::date, 'YYYYMMDD')`, old).Scan(&parts); err != nil || parts != 0 {
		t.Fatalf("the old day's partition is still there (%d, %v)", parts, err)
	}
}

func TestWriterDropsWhenFull(t *testing.T) {
	st, _ := fresh(t)
	if err := st.Maintain(ctx, time.Now(), nil, nil); err != nil {
		t.Fatal(err)
	}
	w := signals.NewWriter(st, 2)
	e := uuid.New()
	for range 5 {
		w.Record(signals.Signal{EnterpriseID: e, Class: signals.GitAccess}) // the queue holds 2
	}
	if err := w.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := st.List(ctx, signals.Query{EnterpriseID: e})
	if err != nil || len(got) != 2 {
		t.Fatalf("got %d (%v), want the 2 the queue held", len(got), err)
	}
	// A nil writer and a writer with no store record nothing, and don't panic.
	var nilw *signals.Writer
	nilw.Record(signals.Signal{})
	signals.NewWriter(nil, 1).Record(signals.Signal{})
}

func TestWriterRun(t *testing.T) {
	st, _ := fresh(t)
	if err := st.Maintain(ctx, time.Now(), nil, nil); err != nil {
		t.Fatal(err)
	}
	w := signals.NewWriter(st, 100)
	w.Flush = 10 * time.Millisecond
	e := uuid.New()
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { w.Run(rctx); close(done) }()
	for range 3 {
		w.Record(signals.Signal{EnterpriseID: e, Class: signals.ArchiveDownload})
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := st.List(ctx, signals.Query{EnterpriseID: e})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after 5s: %d rows", len(got))
		}
		time.Sleep(20 * time.Millisecond)
	}
	// What is queued when ctx ends is still written.
	w.Record(signals.Signal{EnterpriseID: e, Class: signals.ArchiveDownload})
	cancel()
	<-done
	got, err := st.List(ctx, signals.Query{EnterpriseID: e})
	if err != nil || len(got) != 4 {
		t.Fatalf("after Run ended: %d (%v)", len(got), err)
	}
}
