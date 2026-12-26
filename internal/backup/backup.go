// Package backup makes the cuts that let Hagane's databases and gitdb's be
// restored to one moment, and checks that they can be
// (docs/design/backup-restore.md §1, §2).
//
// A cut is a restore point of one name in each database
// (pg_create_restore_point), made every Interval by whichever server
// claims its slot in backup_cuts. It is restorable once every database's
// WAL archive has the segment that holds its point, and, for each database
// whose catalog Hagane reads, a base backup ended before it. The Postgres
// backups themselves (base backups and WAL archiving) are WAL-G's or
// pgBackRest's; this package only names points in them and watches how
// far they reach.
package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The defaults Dan decided (2026-12-26).
const (
	DefaultInterval = time.Hour
	DefaultWindow   = 14 * 24 * time.Hour
)

// The databases' names, in cuts and metrics.
const (
	Hagane  = "hagane"
	Signals = "signals"
	Graph   = "graph"
	Gitdb   = "gitdb"
)

// Point is where a restore point is in one database, or why it isn't.
type Point struct {
	LSN      string    `json:"lsn,omitempty"`
	Timeline int32     `json:"timeline,omitempty"`
	WALFile  string    `json:"wal_file,omitempty"`
	Created  time.Time `json:"created_at,omitzero"`
	Error    string    `json:"error,omitempty"`
}

// Archive is how far a database's WAL archiving has got.
type Archive struct {
	// Archiving is false with archive_mode off: nothing can be restored.
	Archiving bool
	// LastWAL is the last segment archived ("" before the first), at
	// LastAt.
	LastWAL string
	LastAt  time.Time
	// Failed counts failed attempts since the statistics were reset.
	Failed int64
	// CurrentWAL holds the current WAL location; LastWAL too when
	// everything written is archived. "" on a standby.
	CurrentWAL string
	Now        time.Time
}

// Has says whether the archive has segment walFile, and so everything up
// to a point in it. Segment names sort by timeline, then position.
func (a Archive) Has(walFile string) bool {
	return a.Archiving && a.LastWAL != "" && walFile != "" && a.LastWAL >= walFile
}

// Behind is how much of the database's recent history isn't archived yet,
// as a time: zero when everything written is, and ok false when nothing
// can be restored at all.
func (a Archive) Behind() (d time.Duration, ok bool) {
	if !a.Archiving || a.LastWAL == "" {
		return 0, false
	}
	if a.CurrentWAL != "" && a.CurrentWAL <= a.LastWAL {
		return 0, true
	}
	return max(a.Now.Sub(a.LastAt), 0), true
}

// Database is one database a cut names a point in.
type Database interface {
	RestorePoint(ctx context.Context, name string) (Point, error)
	Archive(ctx context.Context) (Archive, error)
}

// PG is a Database on one of Hagane's own: its prefix_restore_point and
// prefix_wal_archive functions (hagane, signals, cb).
type PG struct {
	Pool   *pgxpool.Pool
	Prefix string
}

// RestorePoint implements Database.
func (p PG) RestorePoint(ctx context.Context, name string) (Point, error) {
	var pt Point
	err := p.Pool.QueryRow(ctx, `SELECT lsn, timeline, wal_file, created_at FROM `+p.Prefix+`_restore_point($1)`, name).
		Scan(&pt.LSN, &pt.Timeline, &pt.WALFile, &pt.Created)
	return pt, err
}

// Archive implements Database.
func (p PG) Archive(ctx context.Context) (Archive, error) {
	var (
		a         Archive
		last, cur *string
		at        *time.Time
	)
	err := p.Pool.QueryRow(ctx, `SELECT archiving, last_archived_wal, last_archived_at, archive_failed, current_wal_file, now_
		FROM `+p.Prefix+`_wal_archive()`).Scan(&a.Archiving, &last, &at, &a.Failed, &cur, &a.Now)
	if last != nil {
		a.LastWAL = *last
	}
	if cur != nil {
		a.CurrentWAL = *cur
	}
	if at != nil {
		a.LastAt = *at
	}
	return a, err
}

// Manifests keep each cut's manifest where the database can't change it,
// as auditlog.Store keeps anchors.
type Manifests interface {
	Put(ctx context.Context, key string, body []byte, retainUntil time.Time) (location string, err error)
}

// Options configure a Worker.
type Options struct {
	// Databases are the databases each cut names a point in, by name.
	Databases map[string]Database
	// Manifests, if set, gets each cut's manifest, under object lock.
	Manifests Manifests
	// Interval is how often a cut is made (DefaultInterval); Window is
	// how far back restores reach (DefaultWindow), and so how long cuts
	// are kept.
	Interval, Window time.Duration
	// Catalogs list some databases' base backups, by name. A database
	// without one is unchecked: its base backups are taken on trust.
	Catalogs map[string]Catalog
	// BaseEvery is how often Once reads the catalogs (DefaultBaseEvery).
	BaseEvery time.Duration
	Now       func() time.Time
}

// DefaultBaseEvery is how often the catalogs are read: listing a WAL
// archive's history files means listing the archive.
const DefaultBaseEvery = 10 * time.Minute

// Bases is what one database's catalog lists.
type Bases struct {
	Catalog string
	Backups []BaseBackup // oldest first
	Err     error
	Read    time.Time
}

// Newest is the newest base backup, if any.
func (b Bases) Newest() (BaseBackup, bool) {
	if len(b.Backups) == 0 {
		return BaseBackup{}, false
	}
	return b.Backups[len(b.Backups)-1], true
}

// Before says whether a base backup ended before p.
func (b Bases) Before(p Point) bool {
	return slices.ContainsFunc(b.Backups, func(bb BaseBackup) bool { return bb.Before(p) })
}

// Worker makes cuts and checks them, on Hagane's database (pool, as
// hagane_app with no principal).
type Worker struct {
	pool *pgxpool.Pool
	o    Options

	mu    sync.Mutex
	bases map[string]Bases // the catalogs, as last read
}

// New makes a Worker.
func New(pool *pgxpool.Pool, o Options) *Worker {
	if o.Interval <= 0 {
		o.Interval = DefaultInterval
	}
	if o.Window <= 0 {
		o.Window = DefaultWindow
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.BaseEvery <= 0 {
		o.BaseEvery = DefaultBaseEvery
	}
	return &Worker{pool: pool, o: o, bases: map[string]Bases{}}
}

// Name is the cut's name for slot: the same in every database.
func Name(slot time.Time) string { return "hagane-" + slot.UTC().Format("20060102T150405Z") }

// Run makes and checks cuts every minute (or every Interval, if shorter)
// until ctx ends.
func (w *Worker) Run(ctx context.Context) {
	every := min(time.Minute, w.o.Interval)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := metrics.Run(ctx, "backup", func(ctx context.Context) error { _, err := w.Once(ctx); return err }); err != nil {
			slog.ErrorContext(ctx, "backup: cut", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Status is what Once found: the cuts inside the window, newest first,
// and each database's archive.
type Status struct {
	Cuts     []Cut
	Archives map[string]Archive
	// Errors are the databases whose archive couldn't be read.
	Errors map[string]error
	// Bases are the base backups of the databases with a catalog.
	Bases map[string]Bases
	// RestorableAge is how far behind now a restore of every database
	// could land (the RPO); ok false when one can't be restored at all.
	RestorableAge time.Duration
	Restorable    bool
	// Made is the cut this round made, if any.
	Made *Cut
}

// Cut is one cut, as backup_cuts keeps it.
type Cut struct {
	Slot       time.Time
	Name       string
	Created    time.Time
	Points     map[string]Point
	Complete   bool
	Restorable *time.Time
	Manifest   string
}

// manifest is what goes to the anchor bucket.
type manifest struct {
	Name    string           `json:"name"`
	Slot    time.Time        `json:"slot"`
	Created time.Time        `json:"created_at"`
	Points  map[string]Point `json:"points"`
}

// Once makes this slot's cut if no server has, marks the cuts every
// archive now has as restorable, and sets the metrics.
func (w *Worker) Once(ctx context.Context) (Status, error) { return w.round(ctx, true) }

// Status reads the cuts and archives, and changes nothing.
func (w *Worker) Status(ctx context.Context) (Status, error) { return w.round(ctx, false) }

func (w *Worker) round(ctx context.Context, act bool) (Status, error) {
	q := db.New(w.pool)
	now := w.o.Now()
	slot := now.UTC().Truncate(w.o.Interval)
	st := Status{Archives: map[string]Archive{}, Errors: map[string]error{}, Bases: w.readBases(ctx, now, !act)}
	claimed := false
	if act {
		var err error
		claimed, err = q.BackupClaim(ctx, db.BackupClaimParams{Slot: slot, Name: Name(slot), KeepSeconds: (w.o.Window + w.o.Interval).Seconds()})
		if err != nil {
			return st, fmt.Errorf("claim: %w", err)
		}
	}
	if claimed {
		c, err := w.cut(ctx, q, slot, now)
		if err != nil {
			return st, err
		}
		st.Made = &c
	}
	for _, n := range slices.Sorted(maps.Keys(w.o.Databases)) {
		a, err := w.o.Databases[n].Archive(ctx)
		if err != nil {
			st.Errors[n] = err
			continue
		}
		st.Archives[n] = a
	}
	st.RestorableAge, st.Restorable = w.restorableAge(st)
	rows, err := q.BackupCuts(ctx, now.Add(-w.o.Window))
	if err != nil {
		return st, fmt.Errorf("cuts: %w", err)
	}
	for _, r := range rows {
		c := Cut{Slot: r.Slot, Name: r.Name, Created: r.CreatedAt, Complete: r.Complete, Manifest: r.Manifest}
		if err := json.Unmarshal(r.Points, &c.Points); err != nil {
			return st, fmt.Errorf("cut %s: %w", r.Name, err)
		}
		if !r.RestorableAt.Equal(time.Unix(0, 0)) {
			at := r.RestorableAt
			c.Restorable = &at
		} else if act && c.Complete && w.archived(st, c) {
			if err := q.BackupRestorable(ctx, db.BackupRestorableParams{Slot: c.Slot, At: now}); err != nil {
				return st, fmt.Errorf("restorable: %w", err)
			}
			c.Restorable = &now
		}
		st.Cuts = append(st.Cuts, c)
	}
	if act {
		w.observe(st, now)
	}
	return st, nil
}

// cut names a point in every database, keeps the manifest, and records
// the cut. A database that fails leaves the cut incomplete: it can't be
// restored to, and the next slot tries again.
func (w *Worker) cut(ctx context.Context, q *db.Queries, slot, now time.Time) (Cut, error) {
	c := Cut{Slot: slot, Name: Name(slot), Created: now, Points: map[string]Point{}, Complete: true}
	for _, n := range slices.Sorted(maps.Keys(w.o.Databases)) {
		p, err := w.o.Databases[n].RestorePoint(ctx, c.Name)
		if err != nil {
			p, c.Complete = Point{Error: err.Error()}, false
			slog.ErrorContext(ctx, "backup: restore point", "database", n, "cut", c.Name, "err", err)
		}
		c.Points[n] = p
	}
	body, err := json.MarshalIndent(manifest{Name: c.Name, Slot: slot, Created: now, Points: c.Points}, "", "  ")
	if err != nil {
		return c, err
	}
	if w.o.Manifests != nil {
		loc, err := w.o.Manifests.Put(ctx, "backup/cuts/"+c.Name+".json", body, now.Add(w.o.Window+24*time.Hour))
		if err != nil {
			// The cut stands without it; the database still names it.
			slog.ErrorContext(ctx, "backup: manifest", "cut", c.Name, "err", err)
		}
		c.Manifest = loc
	}
	points, err := json.Marshal(c.Points)
	if err != nil {
		return c, err
	}
	if err := q.BackupRecord(ctx, db.BackupRecordParams{Slot: slot, Points: points, Complete: c.Complete, Manifest: c.Manifest}); err != nil {
		return c, fmt.Errorf("record: %w", err)
	}
	metrics.BackupCut(c.Complete)
	slog.InfoContext(ctx, "backup: cut", "cut", c.Name, "complete", c.Complete)
	return c, nil
}

// archived says whether every database's archive has c's point, and
// every catalog a base backup ended before it.
func (w *Worker) archived(st Status, c Cut) bool {
	for n := range w.o.Databases {
		a, ok := st.Archives[n]
		if !ok || !a.Has(c.Points[n].WALFile) {
			return false
		}
		if b, checked := st.Bases[n]; checked && (b.Err != nil || !b.Before(c.Points[n])) {
			return false
		}
	}
	return true
}

// readBases reads the catalogs that are due (all of them when fresh), and
// returns what each last listed.
func (w *Worker) readBases(ctx context.Context, now time.Time, fresh bool) map[string]Bases {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]Bases{}
	for n, c := range w.o.Catalogs {
		b, ok := w.bases[n]
		// An error, or none listed, is read again every round: the first
		// base backup counts as soon as it's there.
		if fresh || !ok || now.Sub(b.Read) >= w.o.BaseEvery || b.Err != nil || len(b.Backups) == 0 {
			bs, err := c.BaseBackups(ctx)
			b = Bases{Catalog: c.String(), Backups: bs, Err: err, Read: now}
			if err != nil {
				slog.ErrorContext(ctx, "backup: base backups", "database", n, "catalog", c.String(), "err", err)
			}
			w.bases[n] = b
		}
		out[n] = b
	}
	return out
}

func (w *Worker) restorableAge(st Status) (time.Duration, bool) {
	var worst time.Duration
	for n := range w.o.Databases {
		a, ok := st.Archives[n]
		if !ok {
			return 0, false
		}
		d, ok := a.Behind()
		if !ok {
			return 0, false
		}
		// With no base backup, nothing can be restored, however much WAL.
		if b, checked := st.Bases[n]; checked && (b.Err != nil || len(b.Backups) == 0) {
			return 0, false
		}
		worst = max(worst, d)
	}
	return worst, len(w.o.Databases) > 0
}

func (w *Worker) observe(st Status, now time.Time) {
	by := map[string]metrics.BackupArchive{}
	for n := range w.o.Databases {
		a, ok := st.Archives[n]
		ba := metrics.BackupArchive{Known: ok, Archiving: a.Archiving, Failed: a.Failed}
		if d, ok := a.Behind(); ok {
			ba.Behind = d
		} else {
			ba.Behind = -1
		}
		if b, checked := st.Bases[n]; checked {
			ba.BaseChecked = true
			ba.BaseAge, ba.BaseReach = -1, -1
			if nb, ok := b.Newest(); ok && b.Err == nil {
				ba.BaseAge = max(now.Sub(nb.Finished), 0)
				ba.BaseReach = max(now.Sub(b.Backups[0].Finished), 0)
			}
		}
		by[n] = ba
	}
	age, cutAge := time.Duration(-1), time.Duration(-1)
	if st.Restorable {
		age = st.RestorableAge
	}
	for _, c := range st.Cuts {
		if c.Restorable != nil {
			cutAge = now.Sub(c.Slot)
			break
		}
	}
	metrics.Backup(by, age, cutAge)
}
