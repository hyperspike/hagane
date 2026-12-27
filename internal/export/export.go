// Package export writes org exports (docs/design/org-export.md): one
// archive of everything an org has, in Hagane's own format
// (docs/reference/export-format.md), as tar parts in the blob store.
//
// The Worker takes an export under a lease, as the import worker takes a
// repo, and writes it unit by unit: first the org, then each repo. A part
// ends after the unit that takes it past PartSize, and is recorded once it
// is in storage, so a worker that stops is followed by one that carries on
// from the next unit. Each unit is read in one repeatable-read transaction,
// so what's written while it's read is in it whole or not at all.
//
// Records come from the worker-only readers of 00232, one SQL function
// per kind, already in the export's shape; this package adds the files.
package export

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/blobstore"
)

// Format and Version are the manifest's: a reader checks both.
const (
	Format  = "hagane-export"
	Version = 1
)

// Defaults.
const (
	DefaultPartSize = 4 << 30
	DefaultKeep     = 7 * 24 * time.Hour
	lease           = 5 * time.Minute
	attempts        = 6
)

// Bundles gives a repo's history as a git bundle of its branches and tags
// (gitdb's ArchiveService.GetBundle). A repo with no refs is (nil, nil).
// repo is Hagane's id, gitdbID gitdb's.
type Bundles interface {
	Bundle(ctx context.Context, repo string, gitdbID int64) (io.ReadCloser, error)
}

// Options are the Worker's.
type Options struct {
	Pool    *pgxpool.Pool
	Blobs   blobstore.Store
	Bundles Bundles
	// PartSize is where a part ends: after the unit that passes it.
	PartSize int64
	// Keep is how long a finished export is kept.
	Keep time.Duration
	// TempDir holds the part being written and the files it spools.
	TempDir string
	Now     func() time.Time
}

// Worker writes exports.
type Worker struct{ o Options }

// New makes a Worker.
func New(o Options) *Worker {
	if o.PartSize <= 0 {
		o.PartSize = DefaultPartSize
	}
	if o.Keep <= 0 {
		o.Keep = DefaultKeep
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Worker{o: o}
}

// Run does exports' work until ctx ends, looking for more every every.
func (w *Worker) Run(ctx context.Context, every time.Duration) {
	for ctx.Err() == nil {
		worked, err := w.Once(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("exports", "err", err)
		}
		if worked && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(every):
		}
	}
}

// Once sweeps what's to go from storage, then writes the export due first,
// as far as it goes, and says whether there was any work. The export's own
// failure is recorded on it, not returned.
func (w *Worker) Once(ctx context.Context) (bool, error) {
	swept, err := w.sweep(ctx)
	if err != nil || swept {
		return swept, err
	}
	var j job
	err = w.o.Pool.QueryRow(ctx, `SELECT id, lease, org_id, org, enterprise_id, include, units, attempts, created_at
		FROM hagane_export_claim($1, $2)`, w.o.Now(), lease).
		Scan(&j.id, &j.lease, &j.oid, &j.org, &j.eid, &j.include, &j.units, &j.attempts, &j.created)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	j.w = w
	return true, j.run(ctx)
}

// sweep deletes the parts of exports deleted, expired or failed.
func (w *Worker) sweep(ctx context.Context) (bool, error) {
	rows, err := w.o.Pool.Query(ctx, `SELECT id, keys FROM hagane_export_sweep($1, 10)`, w.o.Now())
	if err != nil {
		return false, err
	}
	type gone struct {
		id   uuid.UUID
		keys []string
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (gone, error) {
		var g gone
		return g, r.Scan(&g.id, &g.keys)
	})
	if err != nil {
		return false, err
	}
	for _, g := range all {
		for _, k := range g.keys {
			if err := w.o.Blobs.Delete(ctx, k); err != nil {
				return false, err
			}
		}
		if _, err := w.o.Pool.Exec(ctx, `SELECT hagane_export_swept($1, $2)`, g.id, w.o.Now()); err != nil {
			return false, err
		}
	}
	return len(all) > 0, nil
}

type job struct {
	w              *Worker
	id, lease, oid uuid.UUID
	eid            uuid.UUID
	org            string
	include        []string
	units          []string
	attempts       int
	created        time.Time
	parts          []done // finished before this try
	files          []File
	counts         map[string]int64
	missing        []Missing
	part           *part
	n              int // the part being written
}

// File is one in the archive, as the manifest lists it.
type File struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Part   int    `json:"part"`
}

// Missing is a file a record names that storage didn't have.
type Missing struct {
	Kind string `json:"kind"`
	Repo string `json:"repo"`
	Name string `json:"name"`
}

type done struct {
	n        int
	lastUnit int
	files    []File
	counts   map[string]int64
	missing  []Missing
}

// fatal is a failure trying again won't mend.
type fatal struct{ error }

// errLost ends the work of a worker whose lease went to another, or whose
// export was deleted.
var errLost = errors.New("the export's lease is lost")

func (j *job) run(ctx context.Context) error {
	wctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go j.hold(wctx, stop)
	err := j.work(wctx)
	if j.part != nil {
		j.part.discard()
	}
	if errors.Is(context.Cause(wctx), errLost) || errors.Is(err, errLost) {
		return nil
	}
	if err == nil {
		return nil
	}
	if ctx.Err() != nil { // shutting down: another worker carries on at once
		_, rerr := j.w.o.Pool.Exec(context.WithoutCancel(ctx), `SELECT hagane_export_release($1, $2, '', $3)`, j.id, j.lease, j.w.o.Now())
		return rerr
	}
	var again *time.Time
	var f fatal
	if !errors.As(err, &f) && j.attempts < attempts {
		at := j.w.o.Now().Add(time.Duration(j.attempts*j.attempts) * time.Minute)
		again = &at
	}
	slog.Warn("export failed", "export", j.id, "org", j.org, "attempt", j.attempts, "again", again != nil, "err", err)
	_, rerr := j.w.o.Pool.Exec(ctx, `SELECT hagane_export_release($1, $2, $3, $4)`, j.id, j.lease, err.Error(), again)
	return rerr
}

// hold renews the lease until ctx ends, and stops the work once it's lost.
func (j *job) hold(ctx context.Context, stop context.CancelCauseFunc) {
	t := time.NewTicker(lease / 3)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		var held bool
		err := j.w.o.Pool.QueryRow(ctx, `SELECT hagane_export_renew($1, $2, $3)`, j.id, j.lease, j.w.o.Now().Add(lease)).Scan(&held)
		if err == nil && !held {
			stop(errLost)
			return
		}
	}
}

func (j *job) work(ctx context.Context) error {
	if err := j.plan(ctx); err != nil {
		return err
	}
	next := 0
	for _, d := range j.parts {
		next = d.lastUnit + 1
		j.files = append(j.files, d.files...)
		j.missing = append(j.missing, d.missing...)
		for k, v := range d.counts {
			j.counts[k] += v
		}
	}
	j.n = len(j.parts) + 1
	for i := next; i < len(j.units); i++ {
		if j.part == nil {
			p, err := j.w.newPart(j.n)
			if err != nil {
				return err
			}
			j.part = p
		}
		if err := j.unit(ctx, j.units[i]); err != nil {
			return err
		}
		if j.part.size() >= j.w.o.PartSize || i == len(j.units)-1 {
			if i == len(j.units)-1 {
				if err := j.manifest(); err != nil {
					return err
				}
			}
			if err := j.close(ctx, i); err != nil {
				return err
			}
		}
	}
	var ok bool
	if err := j.w.o.Pool.QueryRow(ctx, `SELECT hagane_export_finish($1, $2, $3, $4)`, j.id, j.lease, j.w.o.Now(), j.w.o.Keep).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errLost
	}
	return nil
}

// plan fixes the units on the first try, and reads the parts done before.
func (j *job) plan(ctx context.Context) error {
	j.counts = map[string]int64{}
	if j.units == nil {
		rows, err := j.w.o.Pool.Query(ctx, `SELECT id FROM hagane_export_repos($1)`, j.oid)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		units := []string{"org"}
		for _, id := range ids {
			units = append(units, "repo:"+id.String())
		}
		b, _ := json.Marshal(units)
		var fixed []byte
		if err := j.w.o.Pool.QueryRow(ctx, `SELECT hagane_export_units($1, $2, $3)`, j.id, j.lease, b).Scan(&fixed); err != nil {
			return err
		}
		if fixed == nil {
			return errLost
		}
		if err := json.Unmarshal(fixed, &j.units); err != nil {
			return err
		}
	}
	rows, err := j.w.o.Pool.Query(ctx, `SELECT n, last_unit, files, counts FROM hagane_export_parts_done($1)`, j.id)
	if err != nil {
		return err
	}
	j.parts, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (done, error) {
		var d done
		var files, counts []byte
		if err := r.Scan(&d.n, &d.lastUnit, &files, &counts); err != nil {
			return d, err
		}
		var c struct {
			Counts  map[string]int64 `json:"counts"`
			Missing []Missing        `json:"missing"`
		}
		if err := json.Unmarshal(counts, &c); err != nil {
			return d, err
		}
		d.counts, d.missing = c.Counts, c.Missing
		return d, json.Unmarshal(files, &d.files)
	})
	return err
}

// unit writes one unit, read in one transaction.
func (j *job) unit(ctx context.Context, u string) error {
	tx, err := j.w.o.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if u == "org" {
		return j.orgUnit(ctx, tx)
	}
	id, ok := strings.CutPrefix(u, "repo:")
	if !ok {
		return fatal{fmt.Errorf("export: unit %q", u)}
	}
	return j.repoUnit(ctx, tx, uuid.MustParse(id))
}

func (j *job) orgUnit(ctx context.Context, tx pgx.Tx) error {
	var org []byte
	if err := tx.QueryRow(ctx, `SELECT hagane_export_org($1)`, j.oid).Scan(&org); err != nil {
		return err
	}
	if org == nil {
		return fatal{errors.New("export: the org is gone")}
	}
	if err := j.json("org.json", org); err != nil {
		return err
	}
	for _, k := range []struct{ file, fn string }{{"roles.jsonl", "roles"}, {"members.jsonl", "members"}, {"teams.jsonl", "teams"}} {
		if err := j.lines(ctx, tx, k.file, k.fn, k.fn, j.oid); err != nil {
			return err
		}
	}
	return nil
}

// kinds are a repo's records, file by file, each from its reader.
var kinds = []string{"labels", "milestones", "issues", "comments", "events", "refs", "reactions", "reviews", "review_comments", "releases"}

func (j *job) repoUnit(ctx context.Context, tx pgx.Tx, rid uuid.UUID) error {
	var repo []byte
	var gid int64
	var name string
	// Through the reader, as the tables' row security shows no one's.
	err := tx.QueryRow(ctx, `SELECT hagane_export_repo(r.id), coalesce(r.gitdb_id, 0), r.name FROM hagane_export_repos($1) r WHERE r.id = $2`,
		j.oid, rid).Scan(&repo, &gid, &name)
	if errors.Is(err, pgx.ErrNoRows) { // deleted since the export began
		return nil
	}
	if err != nil {
		return err
	}
	dir := "repos/" + name + "/"
	if err := j.json(dir+"repo.json", repo); err != nil {
		return err
	}
	j.counts["repos"]++
	if j.w.o.Bundles != nil {
		if err := j.bundle(ctx, dir+"git.bundle", rid, gid); err != nil {
			return err
		}
	}
	for _, k := range kinds {
		if err := j.lines(ctx, tx, dir+k+".jsonl", k, k, rid); err != nil {
			return err
		}
	}
	return j.repoFiles(ctx, tx, name, rid)
}

// bundle spools the repo's bundle, for its size and hash, and adds it.
func (j *job) bundle(ctx context.Context, path string, rid uuid.UUID, gid int64) error {
	rc, err := j.w.o.Bundles.Bundle(ctx, rid.String(), gid)
	if err != nil {
		return fmt.Errorf("export: %s: %w", path, err)
	}
	if rc == nil {
		return nil
	}
	defer rc.Close()
	s, err := j.w.spool(rc)
	if err != nil {
		return fmt.Errorf("export: %s: %w", path, err)
	}
	defer s.remove()
	return j.add(path, s)
}

// lines writes a reader's records as JSON Lines, counted as kind.
func (j *job) lines(ctx context.Context, tx pgx.Tx, path, fn, kind string, arg uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT r FROM hagane_export_`+fn+`($1) r`, arg)
	if err != nil {
		return err
	}
	defer rows.Close()
	s, err := j.w.newSpool()
	if err != nil {
		return err
	}
	defer s.remove()
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return err
		}
		if err := s.line(b); err != nil {
			return err
		}
		j.counts[kind]++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return j.add(path, s)
}

// repoFiles writes the repo's release assets, attachments and Git LFS
// files: each record, and its blob once in the export.
func (j *job) repoFiles(ctx context.Context, tx pgx.Tx, repo string, rid uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT kind, j, blob_key, size, sha256 FROM hagane_export_files($1)`, rid)
	if err != nil {
		return err
	}
	type row struct {
		kind, key, sum string
		j              []byte
		size           int64
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		return x, r.Scan(&x.kind, &x.j, &x.key, &x.size, &x.sum)
	})
	if err != nil {
		return err
	}
	out := map[string]*spool{}
	defer func() {
		for _, s := range out {
			s.remove()
		}
	}()
	for _, k := range []string{"assets", "attachments", "lfs"} {
		s, err := j.w.newSpool()
		if err != nil {
			return err
		}
		out[k] = s
	}
	for _, x := range all {
		sum, ok, err := j.blob(ctx, x.key, x.size, x.sum)
		if err != nil {
			return fmt.Errorf("export: %s %s: %w", repo, x.kind, err)
		}
		rec := x.j
		if !ok {
			name := x.key
			var m struct {
				Name string `json:"name"`
				OID  string `json:"oid"`
			}
			if json.Unmarshal(x.j, &m) == nil {
				name = m.Name + m.OID
			}
			j.missing = append(j.missing, Missing{Kind: x.kind, Repo: repo, Name: name})
			j.counts["missing"]++
		} else if x.sum == "" {
			var v map[string]any
			if err := decode(x.j, &v); err != nil {
				return err
			}
			v["sha256"] = sum
			if rec, err = json.Marshal(v); err != nil {
				return err
			}
		}
		if err := out[x.kind].line(rec); err != nil {
			return err
		}
		j.counts[x.kind]++
	}
	for _, k := range []string{"assets", "attachments", "lfs"} {
		if err := j.add("repos/"+repo+"/"+k+".jsonl", out[k]); err != nil {
			return err
		}
	}
	return nil
}

// blob adds a stored blob under blobs/sha256/, unless the export has it,
// and gives its hash. want is the hash Hagane recorded, checked; empty is
// none recorded. ok is false when storage hasn't the blob.
func (j *job) blob(ctx context.Context, key string, size int64, want string) (string, bool, error) {
	if want != "" && j.has(ctx, want) {
		return want, true, nil
	}
	rc, err := j.w.o.Blobs.Get(ctx, key)
	if errors.Is(err, blobstore.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer rc.Close()
	s, err := j.w.spool(rc)
	if err != nil {
		return "", false, err
	}
	defer s.remove()
	if s.n != size {
		return "", false, fatal{fmt.Errorf("%s is %d bytes, not %d", key, s.n, size)}
	}
	sum := s.sum()
	if want != "" && sum != want {
		return "", false, fatal{fmt.Errorf("%s's SHA-256 is %s, not %s", key, sum, want)}
	}
	if j.has(ctx, sum) {
		return sum, true, nil
	}
	if err := j.add("blobs/sha256/"+sum, s); err != nil {
		return "", false, err
	}
	j.part.blobs = append(j.part.blobs, sum)
	j.counts["blobs"]++
	j.counts["blob_bytes"] += s.n
	return sum, true, nil
}

// has says whether the export holds the blob: in a finished part, or in
// the one being written.
func (j *job) has(ctx context.Context, sum string) bool {
	if j.part != nil && slices.Contains(j.part.blobs, sum) {
		return true
	}
	var ok bool
	_ = j.w.o.Pool.QueryRow(ctx, `SELECT hagane_export_has_blob($1, $2)`, j.id, sum).Scan(&ok)
	return ok
}

func (j *job) json(path string, b []byte) error {
	s, err := j.w.newSpool()
	if err != nil {
		return err
	}
	defer s.remove()
	var v any
	if err := decode(b, &v); err != nil {
		return err
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := s.write(append(out, '\n')); err != nil {
		return err
	}
	return j.add(path, s)
}

// decode reads JSON keeping numbers as they are written.
func decode(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return d.Decode(v)
}

// Manifest is manifest.json.
type Manifest struct {
	Format   string           `json:"format"`
	Version  int              `json:"version"`
	ID       uuid.UUID        `json:"id"`
	Org      string           `json:"org"`
	Created  time.Time        `json:"created_at"`
	Finished time.Time        `json:"finished_at"`
	Include  []string         `json:"include"`
	Parts    int              `json:"parts"`
	Counts   map[string]int64 `json:"counts"`
	Missing  []Missing        `json:"missing"`
	Files    []File           `json:"files"`
}

func (j *job) manifest() error {
	m := Manifest{Format: Format, Version: Version, ID: j.id, Org: j.org, Created: j.created.UTC(), Finished: j.w.o.Now().UTC(),
		Include: j.include, Parts: j.n, Counts: j.counts, Missing: j.missing, Files: append(slices.Clone(j.files), j.part.files...)}
	if m.Include == nil {
		m.Include = []string{}
	}
	if m.Missing == nil {
		m.Missing = []Missing{}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return j.json("manifest.json", b)
}

// add puts a spooled file in the part.
func (j *job) add(path string, s *spool) error {
	if err := j.part.add(path, s, j.created); err != nil {
		return err
	}
	if path != "manifest.json" {
		j.part.files = append(j.part.files, File{Path: path, Size: s.n, SHA256: s.sum(), Part: j.n})
	}
	return nil
}

// close puts the part in storage and records it, last being the index of
// its last unit.
func (j *job) close(ctx context.Context, last int) error {
	p := j.part
	if err := p.finish(); err != nil {
		return err
	}
	key := fmt.Sprintf("exports/%s/%s/%s-%s-%04d.tar", j.eid, j.id, j.org, j.created.UTC().Format("20060102T150405Z"), j.n)
	f, err := os.Open(p.f.Name())
	if err != nil {
		return err
	}
	err = j.w.o.Blobs.Put(ctx, key, f, p.n)
	_ = f.Close()
	if err != nil {
		return err
	}
	files, _ := json.Marshal(p.files)
	if files == nil || string(files) == "null" {
		files = []byte("[]")
	}
	// The part's own counts: what it adds to the parts before.
	counts := map[string]int64{}
	for k, v := range j.counts {
		counts[k] = v - j.before(k)
	}
	missing := j.missing[len(j.missingBefore()):]
	c, _ := json.Marshal(map[string]any{"counts": counts, "missing": missing})
	blobs := p.blobs
	if blobs == nil {
		blobs = []string{}
	}
	var ok bool
	if err := j.w.o.Pool.QueryRow(ctx, `SELECT hagane_export_part_done($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		j.id, j.lease, j.n, key, p.n, hex.EncodeToString(p.h.Sum(nil)), last, files, c, blobs, j.w.o.Now()).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		_ = j.w.o.Blobs.Delete(context.WithoutCancel(ctx), key)
		return errLost
	}
	p.discard()
	j.parts = append(j.parts, done{n: j.n, lastUnit: last, files: p.files, counts: counts, missing: missing})
	j.files = append(j.files, p.files...)
	j.part = nil
	j.n++
	return nil
}

// before is a count's total in the finished parts.
func (j *job) before(k string) int64 {
	var n int64
	for _, d := range j.parts {
		n += d.counts[k]
	}
	return n
}

func (j *job) missingBefore() []Missing {
	var m []Missing
	for _, d := range j.parts {
		m = append(m, d.missing...)
	}
	return m
}

// part is the tar being written, in a temporary file.
type part struct {
	f     *os.File
	tw    *tar.Writer
	h     hash.Hash
	n     int64
	files []File
	blobs []string
}

func (w *Worker) newPart(n int) (*part, error) {
	f, err := os.CreateTemp(w.o.TempDir, "hagane-export-part-"+strconv.Itoa(n)+"-*.tar")
	if err != nil {
		return nil, err
	}
	p := &part{f: f, h: sha256.New()}
	p.tw = tar.NewWriter(io.MultiWriter(f, p.h, (*counter)(&p.n)))
	return p, nil
}

func (p *part) size() int64 { return p.n }

func (p *part) add(path string, s *spool, at time.Time) error {
	hdr := &tar.Header{Name: path, Mode: 0o644, Size: s.n, ModTime: at.UTC().Truncate(time.Second), Typeflag: tar.TypeReg,
		Format: tar.FormatPAX}
	if err := p.tw.WriteHeader(hdr); err != nil {
		return err
	}
	f, err := os.Open(s.f.Name())
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(p.tw, f); err != nil {
		return err
	}
	return nil
}

func (p *part) finish() error {
	if err := p.tw.Close(); err != nil {
		return err
	}
	return p.f.Sync()
}

func (p *part) discard() {
	_ = p.f.Close()
	_ = os.Remove(p.f.Name())
}

type counter int64

func (c *counter) Write(b []byte) (int, error) {
	*c += counter(len(b))
	return len(b), nil
}

// spool is a file being gathered for the tar, whose header needs its size.
type spool struct {
	f *os.File
	h hash.Hash
	n int64
}

func (w *Worker) newSpool() (*spool, error) {
	f, err := os.CreateTemp(w.o.TempDir, "hagane-export-file-*")
	if err != nil {
		return nil, err
	}
	return &spool{f: f, h: sha256.New()}, nil
}

func (w *Worker) spool(r io.Reader) (*spool, error) {
	s, err := w.newSpool()
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(io.MultiWriter(s.f, s.h), r)
	s.n = n
	if err != nil {
		s.remove()
		return nil, err
	}
	return s, nil
}

func (s *spool) write(b []byte) error {
	n, err := s.f.Write(b)
	s.h.Write(b[:n])
	s.n += int64(n)
	return err
}

func (s *spool) line(b []byte) error { return s.write(append(b, '\n')) }

func (s *spool) sum() string { return hex.EncodeToString(s.h.Sum(nil)) }

func (s *spool) remove() {
	_ = s.f.Close()
	_ = os.Remove(s.f.Name())
}
