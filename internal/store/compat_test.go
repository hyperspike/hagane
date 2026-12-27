package store_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

// TestSchemaAndProcesses: hagane_app reads the schema and says it's alive,
// and only workers may; the migrator sees the fleet; a contract migration
// past a binary stops it.
func TestSchemaAndProcesses(t *testing.T) {
	t.Parallel()
	d := pgtest.Shared(t).NewDB(t)
	s, err := store.CheckSchema(ctx, d.App)
	if err != nil {
		t.Fatal(err)
	}
	if s.Version != store.Latest() || s.MinBinary != 0 {
		t.Fatalf("schema %+v, want version %d, min_binary 0", s, store.Latest())
	}

	id := uuid.NewString()
	p := store.Process{ID: id, Kind: "serve", Host: "pod-a", Release: "0.42.0", Revision: "abc", Schema: store.Latest(),
		StartedAt: time.Now()}
	if err := store.Heartbeat(ctx, d.App, p); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, d.App, p); err != nil { // again: an update
		t.Fatal(err)
	}
	// A process gone quiet is dropped by the next heartbeat.
	stale := uuid.NewString()
	if _, err := d.Super.Exec(ctx, `INSERT INTO processes (id, kind, host, release, revision, schema, started_at, seen_at)
		VALUES ($1, 'serve', 'pod-b', '0.41.0', '', 1, now() - interval '1 hour', now() - interval '6 minutes')`, stale); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, d.App, p); err != nil {
		t.Fatal(err)
	}
	ps, err := store.Processes(ctx, d.Super)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].ID != id || ps[0].Host != "pod-a" || ps[0].Release != "0.42.0" {
		t.Fatalf("processes %+v", ps)
	}
	if _, err := d.App.Exec(ctx, `SELECT * FROM processes`); err == nil {
		t.Error("hagane_app read processes directly")
	}
	if err := store.Gone(ctx, d.App, id); err != nil {
		t.Fatal(err)
	}
	if ps, _ := store.Processes(ctx, d.Super); len(ps) != 0 {
		t.Fatalf("after Gone: %+v", ps)
	}

	// A request (a principal set) may not say it's a process.
	tx, err := d.App.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('hagane.principal_id', gen_random_uuid()::text, true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT hagane_process_seen(gen_random_uuid(), 'serve', 'x', 'x', 'x', 1, now())`); err == nil {
		t.Error("a request recorded a process")
	}
	_ = tx.Rollback(ctx)

	if _, err := d.Super.Exec(ctx, `UPDATE schema_compat SET min_binary = $1`, store.Latest()+1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CheckSchema(ctx, d.App); err == nil {
		t.Error("a contract migration past the binary: no error")
	}
}
