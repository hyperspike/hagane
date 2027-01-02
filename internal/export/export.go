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

	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/store/db"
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

// Packages gives a package's manifest or blob from the registry, by
// digest ("sha256:..."): the opt-in packages. repo is Hagane's id.
type Packages interface {
	PackageContent(ctx context.Context, repo, image, digest string, manifest bool) (io.ReadCloser, error)
}

// Options are the Worker's.
type Options struct {
	Pool    *pgxpool.Pool
	Blobs   blobstore.Store
	Bundles Bundles
	// Host is this Hagane's address, for the manifest (HAGANE_BASE_URL).
	Host string
	// Packages is nil without a registry: the opt-in then lists packages
	// without their bytes, each in the manifest's missing.
	Packages Packages
	// PartSize is where a part ends: after the unit that passes it.
	PartSize int64
	// Keep is how long a finished export is kept.
	Keep time.Duration
	// TempDir holds the part being written and the files it spools.
	TempDir string
	// Keys opens audit records' people, sealed under their keys (00520);
	// nil writes sealed roles as stored, empty.
	Keys *auditlog.Keys
	Now  func() time.Time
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
	err = w.o.Pool.QueryRow(ctx, `SELECT id, lease, org_id, org, enterprise_id, include, units, attempts, created_at, kind
		FROM hagane_export_claim($1, $2)`, w.o.Now(), lease).
		Scan(&j.id, &j.lease, &j.oid, &j.org, &j.eid, &j.include, &j.units, &j.attempts, &j.created, &j.kind)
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
	kind           string // org, or direct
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
var errLost = errors.New("the lease is lost")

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
				if err := j.manifest(ctx); err != nil {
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

// KindDirect is a legal hold's export of direct conversations (E4).
const KindDirect = "direct"

// fix records the units planned, or takes those an earlier try fixed.
func (j *job) fix(ctx context.Context) error {
	b, _ := json.Marshal(j.units)
	var fixed []byte
	if err := j.w.o.Pool.QueryRow(ctx, `SELECT hagane_export_units($1, $2, $3)`, j.id, j.lease, b).Scan(&fixed); err != nil {
		return err
	}
	if fixed == nil {
		return errLost
	}
	return json.Unmarshal(fixed, &j.units)
}

// plan fixes the units on the first try, and reads the parts done before.
func (j *job) plan(ctx context.Context) error {
	j.counts = map[string]int64{}
	if j.units == nil && j.kind == KindDirect {
		j.units = []string{"hold", "direct"}
		if err := j.fix(ctx); err != nil {
			return err
		}
	} else if j.units == nil {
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
		j.units = append(units, "projects", "chat", "security", "audit")
		if err := j.fix(ctx); err != nil {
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
	switch u {
	case "org":
		return j.orgUnit(ctx, tx)
	case "projects":
		return j.projectsUnit(ctx, tx)
	case "chat":
		return j.chatUnit(ctx, tx)
	case "security":
		return j.securityUnit(ctx, tx)
	case "audit":
		return j.auditUnit(ctx, tx)
	case "hold":
		return j.holdUnit(ctx, tx)
	case "direct":
		return j.directUnit(ctx, tx)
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
	for _, k := range []struct{ file, fn string }{{"roles.jsonl", "roles"}, {"members.jsonl", "members"}, {"teams.jsonl", "teams"},
		{"labels.jsonl", "org_labels"}, {"cadences.jsonl", "cadences"}} {
		if err := j.lines(ctx, tx, k.file, k.fn, k.fn, j.oid); err != nil {
			return err
		}
	}
	if err := j.settings(ctx, tx, "", nil); err != nil {
		return err
	}
	var avatar []byte
	if err := tx.QueryRow(ctx, `SELECT hagane_export_avatar($1)`, j.oid).Scan(&avatar); err != nil {
		return err
	}
	if avatar != nil {
		s, err := j.w.spool(bytes.NewReader(avatar))
		if err != nil {
			return err
		}
		defer s.remove()
		if err := j.add("avatar", s); err != nil {
			return err
		}
	}
	return nil
}

// settings are what an org and each repo have alike: rid nil is the org's
// own, written at the top; a repo's are in dir.
func (j *job) settings(ctx context.Context, tx pgx.Tx, dir string, rid *uuid.UUID) error {
	for _, k := range []string{"secrets", "variables", "webhooks", "rulesets", "runners", "autolinks", "agent_hidden_paths"} {
		if err := j.lines(ctx, tx, dir+k+".jsonl", k, k, j.oid, rid); err != nil {
			return err
		}
	}
	return nil
}

// kinds are a repo's records, file by file, each from its reader.
var kinds = []string{"labels", "milestones", "issues", "comments", "edits", "events", "refs", "reactions", "reviews", "review_comments", "releases",
	"pins", "forwards", "estimates", "time_entries", "environments", "deploy_keys", "statuses", "checks", "workflows", "trusted", "agent_tasks",
	"mirrors", "evidence"}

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
		if err := j.bundle(ctx, dir+"git.bundle", rid.String(), gid); err != nil {
			return err
		}
		// The wiki (00253), a repo of its own in gitdb, keyed as the server
		// keys it.
		var wiki *int64
		if err := tx.QueryRow(ctx, `SELECT hagane_export_wiki($1)`, rid).Scan(&wiki); err != nil {
			return err
		}
		if wiki != nil {
			if err := j.bundle(ctx, dir+"wiki.bundle", WikiKey(rid), *wiki); err != nil {
				return err
			}
		}
	}
	for _, k := range kinds {
		if err := j.lines(ctx, tx, dir+k+".jsonl", k, k, rid); err != nil {
			return err
		}
	}
	if err := j.settings(ctx, tx, dir, &rid); err != nil {
		return err
	}
	if err := j.blobFiles(ctx, tx, dir, `hagane_export_files($1)`, []string{"assets", "attachments", "lfs"}, rid); err != nil {
		return err
	}
	if slices.Contains(j.include, "runs") {
		if err := j.runs(ctx, tx, dir, rid); err != nil {
			return err
		}
	}
	if slices.Contains(j.include, "artifacts") {
		if err := j.artifacts(ctx, tx, dir, rid); err != nil {
			return err
		}
	}
	if slices.Contains(j.include, "packages") {
		if err := j.packages(ctx, tx, dir, rid); err != nil {
			return err
		}
	}
	return nil
}

// WikiKey is the server's key for a repo's wiki: "wiki-" and the repo's id.
func WikiKey(rid uuid.UUID) string { return "wiki-" + rid.String() }

// bundle spools a repo's bundle, for its size and hash, and adds it. repo
// is the server's key for it.
func (j *job) bundle(ctx context.Context, path, repo string, gid int64) error {
	rc, err := j.w.o.Bundles.Bundle(ctx, repo, gid)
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
func (j *job) lines(ctx context.Context, tx pgx.Tx, path, fn, kind string, args ...any) error {
	ph := make([]string, len(args))
	for i := range args {
		ph[i] = "$" + strconv.Itoa(i+1)
	}
	rows, err := tx.Query(ctx, `SELECT r FROM hagane_export_`+fn+`(`+strings.Join(ph, ", ")+`) r`, args...)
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

// blobFiles writes the records from reader from, of each kind in kinds, to
// dir: each record, and its blob once in the export.
func (j *job) blobFiles(ctx context.Context, tx pgx.Tx, dir, from string, kinds []string, arg uuid.UUID) error {
	repo := strings.TrimSuffix(strings.TrimPrefix(dir, "repos/"), "/")
	rows, err := tx.Query(ctx, `SELECT kind, j, blob_key, size, sha256 FROM `+from, arg)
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
	for _, k := range kinds {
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
	for _, k := range kinds {
		if err := j.add(dir+k+".jsonl", out[k]); err != nil {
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
	sum, err := j.put(ctx, key, rc, size, want)
	return sum, err == nil, err
}

// put adds a file's bytes under blobs/sha256/, unless the export has them,
// checking its size and, when want isn't empty, its hash.
func (j *job) put(ctx context.Context, what string, r io.Reader, size int64, want string) (string, error) {
	s, err := j.w.spool(r)
	if err != nil {
		return "", err
	}
	defer s.remove()
	if size >= 0 && s.n != size {
		return "", fatal{fmt.Errorf("%s is %d bytes, not %d", what, s.n, size)}
	}
	sum := s.sum()
	if want != "" && sum != want {
		return "", fatal{fmt.Errorf("%s's SHA-256 is %s, not %s", what, sum, want)}
	}
	if j.has(ctx, sum) {
		return sum, nil
	}
	if err := j.add("blobs/sha256/"+sum, s); err != nil {
		return "", err
	}
	j.part.blobs = append(j.part.blobs, sum)
	j.counts["blobs"]++
	j.counts["blob_bytes"] += s.n
	return sum, nil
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
	Format  string    `json:"format"`
	Version int       `json:"version"`
	ID      uuid.UUID `json:"id"`
	// Kind is "org", or "direct" for a legal hold's export of direct
	// conversations, which has no org and isn't imported.
	Kind string `json:"kind"`
	Org  string `json:"org"`
	// Host is the Hagane it came from, as HAGANE_BASE_URL says, and
	// Enterprise its enterprise's id there: who its logins are.
	Host       string           `json:"host"`
	Enterprise uuid.UUID        `json:"enterprise"`
	Created    time.Time        `json:"created_at"`
	Finished   time.Time        `json:"finished_at"`
	Include    []string         `json:"include"`
	Parts      int              `json:"parts"`
	Counts     map[string]int64 `json:"counts"`
	Missing    []Missing        `json:"missing"`
	// LeftOut is what the org has that the export doesn't, by kind, with
	// why: an import adds it to its own left_out.
	LeftOut map[string]LeftOut `json:"left_out"`
	Files   []File             `json:"files"`
}

// LeftOut is a kind of record not brought, how many, and why.
type LeftOut struct {
	Count int64  `json:"count"`
	Why   string `json:"why"`
}

func (j *job) manifest(ctx context.Context) error {
	m := Manifest{Format: Format, Version: Version, ID: j.id, Kind: j.kind, Org: j.org, Host: j.w.o.Host, Enterprise: j.eid, Created: j.created.UTC(), Finished: j.w.o.Now().UTC(),
		Include: j.include, Parts: j.n, Counts: j.counts, Missing: j.missing, LeftOut: map[string]LeftOut{}, Files: append(slices.Clone(j.files), j.part.files...)}
	if j.kind != KindDirect {
		var left []byte
		if err := j.w.o.Pool.QueryRow(ctx, `SELECT hagane_export_left_out($1)`, j.oid).Scan(&left); err != nil {
			return err
		}
		if err := json.Unmarshal(left, &m.LeftOut); err != nil {
			return err
		}
	}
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

// projectsUnit writes the org's projects, each in a directory of its own.
func (j *job) projectsUnit(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT id, number, j FROM hagane_export_projects($1)`, j.oid)
	if err != nil {
		return err
	}
	type project struct {
		id     uuid.UUID
		number int64
		j      []byte
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (project, error) {
		var p project
		return p, r.Scan(&p.id, &p.number, &p.j)
	})
	if err != nil {
		return err
	}
	for _, p := range all {
		dir := "projects/" + strconv.FormatInt(p.number, 10) + "/"
		if err := j.json(dir+"project.json", p.j); err != nil {
			return err
		}
		j.counts["projects"]++
		if err := j.lines(ctx, tx, dir+"items.jsonl", "project_items", "project_items", p.id); err != nil {
			return err
		}
		if err := j.lines(ctx, tx, dir+"views.jsonl", "project_views", "project_views", p.id); err != nil {
			return err
		}
	}
	return nil
}

// chatUnit writes the org's channels and threads, and their files.
// holdUnit writes hold.json: the hold, and who asked for its export, and why.
func (j *job) holdUnit(ctx context.Context, tx pgx.Tx) error {
	var b []byte
	if err := tx.QueryRow(ctx, `SELECT hagane_export_hold($1)`, j.id).Scan(&b); err != nil {
		return err
	}
	if b == nil {
		return fatal{errors.New("export: the hold is gone")}
	}
	return j.json("hold.json", b)
}

// directUnit writes the direct conversations a hold keeps, as chatUnit
// writes an org's channels, with deleted messages and files too.
func (j *job) directUnit(ctx context.Context, tx pgx.Tx) error {
	return j.conversations(ctx, tx, `hagane_export_direct_conversations($1)`, "direct_messages", `hagane_export_direct_files($1)`, j.id)
}

func (j *job) chatUnit(ctx context.Context, tx pgx.Tx) error {
	return j.conversations(ctx, tx, `hagane_export_conversations($1)`, "messages", `hagane_export_chat_files($1)`, j.oid)
}

// conversations writes chat/: each conversation from list, its messages
// from the reader named, and its files.
func (j *job) conversations(ctx context.Context, tx pgx.Tx, list, messages, files string, arg uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT id, j FROM `+list, arg)
	if err != nil {
		return err
	}
	type conv struct {
		id uuid.UUID
		j  []byte
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (conv, error) {
		var c conv
		return c, r.Scan(&c.id, &c.j)
	})
	if err != nil {
		return err
	}
	out, err := j.w.newSpool()
	if err != nil {
		return err
	}
	defer out.remove()
	for _, c := range all {
		if err := out.line(c.j); err != nil {
			return err
		}
		j.counts["conversations"]++
		if err := j.lines(ctx, tx, "chat/"+c.id.String()+"/messages.jsonl", messages, "messages", c.id); err != nil {
			return err
		}
	}
	if err := j.add("chat/conversations.jsonl", out); err != nil {
		return err
	}
	return j.blobFiles(ctx, tx, "chat/", files, []string{"attachments"}, arg)
}

func (j *job) securityUnit(ctx context.Context, tx pgx.Tx) error {
	if err := j.lines(ctx, tx, "security/findings.jsonl", "findings", "findings", j.oid); err != nil {
		return err
	}
	return j.lines(ctx, tx, "security/freezes.jsonl", "freezes", "freezes", j.oid)
}

// auditLines writes audit/records.jsonl: hagane_export_audit's records,
// their people opened where they were sealed, and the roles shredded.
func (j *job) auditLines(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT r FROM hagane_export_audit($1) r`, j.id)
	if err != nil {
		return err
	}
	defer rows.Close()
	s, err := j.w.newSpool()
	if err != nil {
		return err
	}
	defer s.remove()
	var batch []map[string]any
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := j.revealAudit(ctx, db.New(tx), batch); err != nil {
			return err
		}
		for _, r := range batch {
			b, err := json.Marshal(r)
			if err != nil {
				return err
			}
			if err := s.line(b); err != nil {
				return err
			}
			j.counts["audit"]++
		}
		batch = batch[:0]
		return nil
	}
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return err
		}
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		var r map[string]any
		if err := d.Decode(&r); err != nil {
			return err
		}
		if batch = append(batch, r); len(batch) == 500 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	return j.add("audit/records.jsonl", s)
}

// revealAudit opens the sealed roles of recs, in place.
func (j *job) revealAudit(ctx context.Context, q *db.Queries, recs []map[string]any) error {
	str := func(r map[string]any, k string) string { v, _ := r[k].(string); return v }
	num := func(r map[string]any, k string) int64 {
		n, _ := r[k].(json.Number)
		v, _ := n.Int64()
		return v
	}
	rows := make([]auditlog.Row, len(recs))
	for i, r := range recs {
		rows[i] = auditlog.Row{Seq: num(r, "seq"), PiiVersion: int16(num(r, "pii_version")), PiiShredded: int16(num(r, "pii_shredded")), // #nosec G115 -- pii_version and pii_shredded come from this Hagane's own smallint columns
			ActorLogin: str(r, "actor"), OnBehalfLogin: str(r, "on_behalf_of"), ApprovedByLogin: str(r, "approved_by"),
			SourceIp: str(r, "source_ip"), UserAgent: str(r, "user_agent"), PiiSalts: make([][]byte, 3)}
		if ss, ok := r["salts"].([]any); ok { // salts not sealed yet
			for k := range min(len(ss), 3) {
				if h, ok := ss[k].(string); ok && h != "" {
					rows[i].PiiSalts[k], _ = hex.DecodeString(h)
				}
			}
		}
	}
	rv, err := auditlog.RevealOr(ctx, j.w.o.Keys, q, j.eid, rows)
	if err != nil {
		return err
	}
	for i, r := range recs {
		x := rows[i]
		for k, v := range map[string]string{"actor": x.ActorLogin, "on_behalf_of": x.OnBehalfLogin, "approved_by": x.ApprovedByLogin,
			"source_ip": x.SourceIp, "user_agent": x.UserAgent} {
			if v != "" {
				r[k] = v
			} else {
				delete(r, k)
			}
		}
		if x.PiiVersion == 1 {
			salts := make([]string, 3)
			for j, salt := range rv[i].Salts {
				salts[j] = hex.EncodeToString(salt)
			}
			r["salts"] = salts
		}
		delete(r, "pii_shredded") // shredded says it by name
		if len(rv[i].Shredded) > 0 {
			r["shredded"] = rv[i].Shredded
		}
	}
	return nil
}

// auditUnit writes the org's audit records, and what proves them.
func (j *job) auditUnit(ctx context.Context, tx pgx.Tx) error {
	if err := j.auditLines(ctx, tx); err != nil {
		return err
	}
	var chain []byte
	if err := tx.QueryRow(ctx, `SELECT hagane_export_audit_chain($1)`, j.id).Scan(&chain); err != nil {
		return err
	}
	return j.json("audit/chain.json", chain)
}

// runs writes the repo's Actions runs, and each try's log beside them.
func (j *job) runs(ctx context.Context, tx pgx.Tx, dir string, rid uuid.UUID) error {
	if err := j.lines(ctx, tx, dir+"runs.jsonl", "runs", "runs", rid); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT task_id, path FROM hagane_export_run_logs($1)`, rid)
	if err != nil {
		return err
	}
	type log struct {
		task int64
		path string
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (log, error) {
		var l log
		return l, r.Scan(&l.task, &l.path)
	})
	if err != nil {
		return err
	}
	for _, l := range all {
		if err := j.log(ctx, tx, dir+l.path, l.task); err != nil {
			return err
		}
	}
	return nil
}

// log writes a try's log as the runner sent it: a line each, with its time.
func (j *job) log(ctx context.Context, tx pgx.Tx, path string, task int64) error {
	rows, err := tx.Query(ctx, `SELECT at, content FROM hagane_export_log_lines($1)`, task)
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
		var at time.Time
		var line string
		if err := rows.Scan(&at, &line); err != nil {
			return err
		}
		if err := s.write([]byte(at.UTC().Format(time.RFC3339Nano) + " " + line + "\n")); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	j.counts["logs"]++
	return j.add(path, s)
}

// artifacts writes the repo's Actions artifacts: each record, and its file
// from its blocks in order.
func (j *job) artifacts(ctx context.Context, tx pgx.Tx, dir string, rid uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT j, coalesce(keys, '{}'), size FROM hagane_export_artifacts($1, $2)`, rid, j.w.o.Now())
	if err != nil {
		return err
	}
	type artifact struct {
		j    []byte
		keys []string
		size int64
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (artifact, error) {
		var a artifact
		return a, r.Scan(&a.j, &a.keys, &a.size)
	})
	if err != nil {
		return err
	}
	out, err := j.w.newSpool()
	if err != nil {
		return err
	}
	defer out.remove()
	for _, a := range all {
		var v map[string]any
		if err := decode(a.j, &v); err != nil {
			return err
		}
		sum, err := j.blocks(ctx, a.keys, a.size)
		if errors.Is(err, blobstore.ErrNotFound) {
			j.missing = append(j.missing, Missing{Kind: "artifacts", Repo: strings.TrimSuffix(strings.TrimPrefix(dir, "repos/"), "/"),
				Name: fmt.Sprint(v["run"], "/", v["name"])})
			j.counts["missing"]++
		} else if err != nil {
			return err
		} else {
			v["sha256"] = sum
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if err := out.line(b); err != nil {
			return err
		}
		j.counts["artifacts"]++
	}
	return j.add(dir+"artifacts.jsonl", out)
}

// blocks puts the blocks' bytes together as one file.
func (j *job) blocks(ctx context.Context, keys []string, size int64) (string, error) {
	pr, pw := io.Pipe()
	go func() {
		for _, k := range keys {
			rc, err := j.w.o.Blobs.Get(ctx, k)
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			_, err = io.Copy(pw, rc)
			_ = rc.Close()
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
		}
		_ = pw.Close()
	}()
	sum, err := j.put(ctx, "an artifact", pr, size, "")
	_ = pr.CloseWithError(io.ErrClosedPipe) // ends the copy when put stopped early
	return sum, err
}

// packages writes the repo's images: their manifests and tags, and the
// manifests' and layers' bytes from the registry.
func (j *job) packages(ctx context.Context, tx pgx.Tx, dir string, rid uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT r FROM hagane_export_packages($1) r`, rid)
	if err != nil {
		return err
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return err
	}
	out, err := j.w.newSpool()
	if err != nil {
		return err
	}
	defer out.remove()
	repo := strings.TrimSuffix(strings.TrimPrefix(dir, "repos/"), "/")
	for _, b := range all {
		var p struct {
			Image     string `json:"image"`
			Manifests []struct {
				Digest string   `json:"digest"`
				Size   int64    `json:"size"`
				Layers []string `json:"layers"`
			} `json:"manifests"`
		}
		if err := json.Unmarshal(b, &p); err != nil {
			return err
		}
		for _, m := range p.Manifests {
			if err := j.content(ctx, repo, rid, p.Image, m.Digest, m.Size, true); err != nil {
				return err
			}
			for _, l := range m.Layers {
				if err := j.content(ctx, repo, rid, p.Image, l, -1, false); err != nil {
					return err
				}
			}
		}
		if err := out.line(b); err != nil {
			return err
		}
		j.counts["packages"]++
	}
	return j.add(dir+"packages.jsonl", out)
}

// content adds a manifest's or a layer's bytes, named by its digest.
func (j *job) content(ctx context.Context, repo string, rid uuid.UUID, image, digest string, size int64, manifest bool) error {
	want, ok := strings.CutPrefix(digest, "sha256:")
	if !ok {
		return fatal{fmt.Errorf("export: %s's digest %q", image, digest)}
	}
	if j.has(ctx, want) {
		return nil
	}
	gone := func() {
		j.missing = append(j.missing, Missing{Kind: "packages", Repo: repo, Name: image + "@" + digest})
		j.counts["missing"]++
	}
	if j.w.o.Packages == nil {
		gone()
		return nil
	}
	rc, err := j.w.o.Packages.PackageContent(ctx, rid.String(), image, digest, manifest)
	if errors.Is(err, blobstore.ErrNotFound) {
		gone()
		return nil
	}
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = j.put(ctx, image+"@"+digest, rc, size, want)
	return err
}

// Fatal marks err as one that trying again won't mend.
func Fatal(err error) error { return fatal{err} }
