package backup_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/backup"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for k, v := range files {
		p := filepath.Join(root, filepath.FromSlash(k))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCatalogs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write(t, root, map[string]string{
		// WAL-G: a finished backup's sentinel, and another's files with
		// no sentinel yet (it's still running).
		"walg/basebackups_005/base_000000010000000000000003_backup_stop_sentinel.json": `{"LSN":50331688,"FinishLSN":50331960,` +
			`"StartTime":"2026-12-26T09:00:00Z","FinishTime":"2026-12-26T09:05:00Z","PgVersion":180000}`,
		"walg/basebackups_005/base_000000020000000000000009/metadata.json": `{}`,
		"walg/wal_005/000000010000000000000003.lz4":                        "x",
		// pgBackRest: two backups, one damaged.
		"pgbr/backup/main/backup.info": `[backrest]
backrest-format=5

[backup:current]
20261226-090000F={"backrest-format":5,"backup-archive-start":"000000010000000000000003","backup-archive-stop":"000000010000000000000003","backup-error":false,"backup-lsn-start":"0/3000028","backup-lsn-stop":"0/3000138","backup-timestamp-start":1766739600,"backup-timestamp-stop":1766739900,"backup-type":"full"}
20261226-100000F={"backrest-format":5,"backup-archive-start":"000000010000000000000005","backup-error":true,"backup-lsn-start":"0/5000028","backup-lsn-stop":"0/5000138","backup-timestamp-start":1766743200,"backup-timestamp-stop":1766743500}

[db]
db-id=1
`,
		// A plain archive: WAL segments and one backup history file.
		"wal/000000010000000000000006": "segment",
		"wal/000000010000000000000006.00000028.backup": `START WAL LOCATION: 0/6000028 (file 000000010000000000000006)
STOP WAL LOCATION: 0/6000138 (file 000000010000000000000006)
CHECKPOINT LOCATION: 0/6000080
BACKUP METHOD: streamed
BACKUP FROM: primary
START TIME: 2026-12-26 19:41:28 UTC
LABEL: drill
START TIMELINE: 1
STOP TIME: 2026-12-26 19:41:29 UTC
STOP TIMELINE: 1
`,
	})
	for _, c := range []struct {
		setting string
		want    backup.BaseBackup
	}{
		{"wal-g:file://" + root + "/walg", backup.BaseBackup{Name: "base_000000010000000000000003", Timeline: 1, StartLSN: 0x3000028, StopLSN: 0x3000138,
			Started: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC), Finished: time.Date(2026, 12, 26, 9, 5, 0, 0, time.UTC)}},
		{"pgbackrest:file://" + root + "/pgbr#main", backup.BaseBackup{Name: "20261226-090000F", Timeline: 1, StartLSN: 0x3000028, StopLSN: 0x3000138,
			Started: time.Unix(1766739600, 0).UTC(), Finished: time.Unix(1766739900, 0).UTC()}},
		{"archive:file://" + root + "/wal", backup.BaseBackup{Name: "drill", Timeline: 1, StartLSN: 0x6000028, StopLSN: 0x6000138,
			Started: time.Date(2026, 12, 26, 19, 41, 28, 0, time.UTC), Finished: time.Date(2026, 12, 26, 19, 41, 29, 0, time.UTC)}},
	} {
		cat, err := backup.ParseCatalog(ctx, c.setting, backup.CatalogOptions{})
		if err != nil {
			t.Fatalf("%s: %v", c.setting, err)
		}
		got, err := cat.BaseBackups(ctx)
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: %+v, %v", c.setting, got, err)
		}
		if g := got[0]; g.Name != c.want.Name || g.Timeline != c.want.Timeline || g.StartLSN != c.want.StartLSN || g.StopLSN != c.want.StopLSN ||
			!g.Started.Equal(c.want.Started) || !g.Finished.Equal(c.want.Finished) {
			t.Errorf("%s: %+v, want %+v", c.setting, g, c.want)
		}
	}
	for _, bad := range []string{"tar:file:///x", "wal-g", "pgbackrest:file:///x", "archive:file://relative", "archive:http://x/y"} {
		if _, err := backup.ParseCatalog(ctx, bad, backup.CatalogOptions{}); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	// A history file that isn't one fails the listing, so nothing is
	// called restorable from it.
	write(t, root, map[string]string{"wal/000000010000000000000007.00000028.backup": "garbage"})
	cat, _ := backup.ParseCatalog(ctx, "archive:file://"+root+"/wal", backup.CatalogOptions{})
	if _, err := cat.BaseBackups(ctx); err == nil {
		t.Error("a broken history file was read")
	}
}

func TestBefore(t *testing.T) {
	t.Parallel()
	b := backup.BaseBackup{Timeline: 2, StopLSN: 0x3000138}
	for _, c := range []struct {
		p    backup.Point
		want bool
	}{
		{backup.Point{LSN: "0/3000148", Timeline: 2}, true},
		{backup.Point{LSN: "0/3000138", Timeline: 2}, true},
		{backup.Point{LSN: "0/3000100", Timeline: 2}, false},
		{backup.Point{LSN: "0/1000000", Timeline: 3}, true}, // a later timeline branches after it
		{backup.Point{LSN: "1/0", Timeline: 1}, false},      // an earlier one can't reach it
		{backup.Point{LSN: "", Timeline: 2}, false},
	} {
		if got := b.Before(c.p); got != c.want {
			t.Errorf("before %+v: %v", c.p, got)
		}
	}
}

// catalog lists the backups the test sets.
type catalog struct {
	mu      sync.Mutex
	backups []backup.BaseBackup
	err     error
}

func (c *catalog) BaseBackups(context.Context) ([]backup.BaseBackup, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.backups, c.err
}
func (c *catalog) String() string { return "test" }

func TestCutsNeedABaseBackup(t *testing.T) {
	t.Parallel()
	d := pgtest.Shared(t).NewDB(t)
	at := time.Date(2026, 12, 26, 10, 0, 30, 0, time.UTC)
	git := &fake{archive: backup.Archive{Archiving: true, LastWAL: "ffffffffffffffffffffffff", LastAt: at, CurrentWAL: "ffffffffffffffffffffffff", Now: at}}
	cat := &catalog{}
	// Read every hour: a catalog that listed none, or failed, is read again
	// every round anyway.
	w := backup.New(d.App, backup.Options{Databases: map[string]backup.Database{backup.Gitdb: git},
		Catalogs: map[string]backup.Catalog{backup.Gitdb: cat}, BaseEvery: time.Hour, Now: func() time.Time { return at }})
	once := func(why string) backup.Status {
		t.Helper()
		at = at.Add(time.Second) // the catalog is read again each round
		st, err := w.Once(ctx)
		if err != nil {
			t.Fatalf("%s: %v", why, err)
		}
		return st
	}

	// Archived, but no base backup at all: nothing can be restored.
	st := once("none")
	if st.Restorable || len(st.Cuts) != 1 || st.Cuts[0].Restorable != nil {
		t.Errorf("no base backup, yet restorable %v, cut %+v", st.Restorable, st.Cuts)
	}
	// One that ended after the cut's point (0/3000148) can't restore it,
	// though the database can now be restored to now.
	cat.backups = []backup.BaseBackup{{Name: "late", Timeline: 1, StopLSN: 0x3000200, Finished: at}}
	if st = once("late"); !st.Restorable || st.Cuts[0].Restorable != nil {
		t.Errorf("a later base backup: restorable %v, cut %+v", st.Restorable, st.Cuts[0])
	}
	// A catalog that listed some is read again only after BaseEvery.
	early := []backup.BaseBackup{{Name: "early", Timeline: 1, StopLSN: 0x3000100, Finished: at.Add(-time.Hour)}}
	cat.backups = early
	if st = once("cached"); st.Cuts[0].Restorable != nil {
		t.Errorf("the catalog was read again before BaseEvery: cut %+v", st.Cuts[0])
	}
	// The catalog unreadable: nothing is marked, and nothing is restorable.
	at = at.Add(time.Hour)
	cat.err = errors.New("bucket away")
	if st = once("unreadable"); st.Restorable || st.Cuts[0].Restorable != nil || st.Bases[backup.Gitdb].Err == nil {
		t.Errorf("an unreadable catalog: restorable %v, cut %+v", st.Restorable, st.Cuts[0])
	}
	// One that ended before it: the cut is restorable. (The catalog is
	// read again: it failed last round.)
	cat.err = nil
	if st = once("early"); !st.Restorable || st.Cuts[0].Restorable == nil {
		t.Errorf("an earlier base backup: restorable %v, cut %+v", st.Restorable, st.Cuts[0])
	}
	if b, ok := st.Bases[backup.Gitdb].Newest(); !ok || b.Name != "early" {
		t.Errorf("newest %+v", b)
	}
}
