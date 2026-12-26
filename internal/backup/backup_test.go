package backup_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/backup"
	"github.com/hyperspike/hagane/internal/signals/signalstest"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

var ctx = context.Background()

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

// fake is a database whose points and archive the test sets: gitdb's,
// which needs a gitdb.
type fake struct {
	mu      sync.Mutex
	archive backup.Archive
	err     error
	named   []string
}

func (f *fake) RestorePoint(_ context.Context, name string) (backup.Point, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return backup.Point{}, f.err
	}
	f.named = append(f.named, name)
	return backup.Point{LSN: "0/3000148", Timeline: 1, WALFile: "000000010000000000000003", Created: time.Now()}, nil
}

func (f *fake) Archive(context.Context) (backup.Archive, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.archive, nil
}

// lowered stands for a real database's archive, for the test's: the
// test container doesn't archive its WAL.
type lowered struct {
	backup.Database
	archive func() backup.Archive
}

func (l lowered) Archive(context.Context) (backup.Archive, error) { return l.archive(), nil }

type manifests struct {
	mu   sync.Mutex
	keys map[string][]byte
	ret  time.Time
}

func (m *manifests) Put(_ context.Context, key string, body []byte, until time.Time) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys[key], m.ret = body, until
	return "s3://anchors/" + key, nil
}

func TestArchive(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		a      backup.Archive
		has    bool
		behind time.Duration
		ok     bool
	}{
		{backup.Archive{}, false, 0, false},
		{backup.Archive{Archiving: true, Now: now}, false, 0, false},
		{backup.Archive{Archiving: true, LastWAL: "000000010000000000000003", LastAt: now.Add(-time.Minute), CurrentWAL: "000000010000000000000003", Now: now}, true, 0, true},
		{backup.Archive{Archiving: true, LastWAL: "000000010000000000000003", LastAt: now.Add(-time.Minute), CurrentWAL: "000000010000000000000004", Now: now}, true, time.Minute, true},
		{backup.Archive{Archiving: true, LastWAL: "000000010000000000000002", LastAt: now.Add(-time.Hour), CurrentWAL: "000000010000000000000004", Now: now}, false, time.Hour, true},
		{backup.Archive{Archiving: true, LastWAL: "000000020000000000000001", LastAt: now, Now: now}, true, 0, true}, // a later timeline
	} {
		if got := c.a.Has("000000010000000000000003"); got != c.has {
			t.Errorf("%+v: has %v", c.a, got)
		}
		if d, ok := c.a.Behind(); d != c.behind || ok != c.ok {
			t.Errorf("%+v: behind %v %v", c.a, d, ok)
		}
	}
	if got := backup.Name(now.Add(30 * time.Minute).Truncate(time.Hour)); got != "hagane-20261226T120000Z" {
		t.Errorf("name %q", got)
	}
}

// A cut names one restore point in every database, once per slot whoever
// asks; it is restorable once every archive has its points, and not while
// one is missing or failed. The functions are the real ones, on Hagane's
// database and the signals database.
func TestCuts(t *testing.T) {
	d := pgtest.Shared(t).NewDB(t)
	sigs, _ := signalstest.New(t)
	git := &fake{}
	man := &manifests{keys: map[string][]byte{}}
	at := time.Date(2026, 12, 26, 10, 0, 30, 0, time.UTC)

	// Each real database's own archive state, before the test lowers it.
	for n, db := range map[string]backup.Database{"hagane": backup.PG{Pool: d.App, Prefix: "hagane"}, "signals": backup.PG{Pool: sigs.Pool, Prefix: "signals"}} {
		a, err := db.Archive(ctx)
		if err != nil {
			t.Fatalf("%s archive: %v", n, err)
		}
		if a.Now.IsZero() || len(a.CurrentWAL) != 24 {
			t.Errorf("%s archive: %+v", n, a)
		}
	}

	var archived string // the segment every archive has, for now
	arch := func() backup.Archive {
		return backup.Archive{Archiving: true, LastWAL: archived, LastAt: at, CurrentWAL: "ffffffffffffffffffffffff", Now: at}
	}
	dbs := map[string]backup.Database{
		backup.Hagane:  lowered{backup.PG{Pool: d.App, Prefix: "hagane"}, arch},
		backup.Signals: lowered{backup.PG{Pool: sigs.Pool, Prefix: "signals"}, arch},
		backup.Gitdb:   git,
	}
	git.archive = arch()
	w := func() *backup.Worker {
		return backup.New(d.App, backup.Options{Databases: dbs, Manifests: man, Now: func() time.Time { return at }})
	}

	st, err := w().Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Made == nil || !st.Made.Complete || st.Made.Name != "hagane-20261226T100000Z" {
		t.Fatalf("made %+v", st.Made)
	}
	var walFile string
	for _, n := range []string{backup.Hagane, backup.Signals, backup.Gitdb} {
		p := st.Made.Points[n]
		if p.Error != "" || p.LSN == "" || len(p.WALFile) != 24 || p.Timeline < 1 {
			t.Errorf("%s point %+v", n, p)
		}
		walFile = max(walFile, p.WALFile)
	}
	if st.Made.Manifest != "s3://anchors/backup/cuts/hagane-20261226T100000Z.json" {
		t.Errorf("manifest at %q", st.Made.Manifest)
	}
	var m struct {
		Name   string                  `json:"name"`
		Points map[string]backup.Point `json:"points"`
	}
	if err := json.Unmarshal(man.keys["backup/cuts/hagane-20261226T100000Z.json"], &m); err != nil || m.Name != st.Made.Name || len(m.Points) != 3 {
		t.Errorf("manifest %+v %v", m, err)
	}
	if want := at.Add(14*24*time.Hour + 24*time.Hour); !man.ret.Equal(want) {
		t.Errorf("manifest kept until %v, want %v", man.ret, want)
	}
	if st.Restorable || len(st.Cuts) != 1 || st.Cuts[0].Restorable != nil {
		t.Errorf("nothing archived, yet restorable %v, cuts %+v", st.Restorable, st.Cuts)
	}

	// Another server in the same slot makes no second cut.
	at = at.Add(20 * time.Minute)
	if st, err = w().Once(ctx); err != nil || st.Made != nil {
		t.Fatalf("again in the slot: %+v, %v", st.Made, err)
	}
	if len(git.named) != 1 {
		t.Errorf("gitdb named %v", git.named)
	}

	// Once every archive has the points, the cut is restorable.
	archived = walFile
	git.archive = arch()
	if st, err = w().Once(ctx); err != nil {
		t.Fatal(err)
	}
	if !st.Restorable || st.RestorableAge != 0 || st.Cuts[0].Restorable == nil || !st.Cuts[0].Restorable.Equal(at) {
		t.Errorf("archived: restorable %v age %v, cut %+v", st.Restorable, st.RestorableAge, st.Cuts[0])
	}

	// gitdb fails the next slot's point: that cut is incomplete, and never
	// restorable, while the first stays so.
	git.err = errors.New("gitdb is down")
	at = at.Add(time.Hour)
	if st, err = w().Once(ctx); err != nil {
		t.Fatal(err)
	}
	if st.Made == nil || st.Made.Complete || !strings.Contains(st.Made.Points[backup.Gitdb].Error, "gitdb is down") {
		t.Fatalf("incomplete cut %+v", st.Made)
	}
	archived = "ffffffffffffffffffffffff"
	git.archive = arch()
	if st, err = w().Status(ctx); err != nil {
		t.Fatal(err)
	}
	if len(st.Cuts) != 2 || st.Cuts[0].Restorable != nil || st.Cuts[1].Restorable == nil {
		t.Errorf("cuts %+v", st.Cuts)
	}

	// Archiving off in one database: nothing can be restored.
	git.archive = backup.Archive{Now: at}
	if st, err = w().Status(ctx); err != nil || st.Restorable {
		t.Errorf("archiving off: restorable %v, %v", st.Restorable, err)
	}

	// The functions are the worker's: a request's principal can't call them.
	tx, err := d.App.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('hagane.principal_id', gen_random_uuid()::text, true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT hagane_restore_point('x')`); err == nil || !strings.Contains(err.Error(), "worker") {
		t.Errorf("a request made a restore point: %v", err)
	}
	if _, err := d.App.Exec(ctx, `SELECT hagane_restore_point('has space')`); err == nil {
		t.Error("a bad name was taken")
	}
}
