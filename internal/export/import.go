package export

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/secrets"
)

// The importer (E3, docs/design/org-export.md): an export brought into an
// empty org. Its parts are gathered in a directory, every file checked
// against the manifest; then the org is written unit by unit, each unit in
// one transaction that also records it done, so a worker that stops is
// followed by one that goes on from the next. Git comes first in a repo's
// unit, through gitdb, and is never written twice.

// Repos is what the importer asks of gitdb, through the server.
type Repos interface {
	// Make makes the empty repo that Hagane's repo id is imported into,
	// in gitdb's org, and names it; or finds the one made before.
	Make(ctx context.Context, id uuid.UUID, gitdbOrg, name string, gitdbID int64) (int64, error)
	// Load applies a bundle's refs to it, waits for the secret scan, and
	// puts HEAD at branch, if it's there. It gives the generation.
	Load(ctx context.Context, id uuid.UUID, gitdbID int64, bundle io.Reader, branch string) (int64, error)
	// MakeWiki and LoadWiki are Make and Load for the repo's wiki (00253),
	// <name>.wiki beside it, closed while the repo is.
	MakeWiki(ctx context.Context, id uuid.UUID, gitdbOrg, name string, gitdbID int64) (int64, error)
	LoadWiki(ctx context.Context, id uuid.UUID, gitdbID int64, bundle io.Reader) error
}

// ImportOptions are the Importer's.
type ImportOptions struct {
	Pool    *pgxpool.Pool
	Blobs   blobstore.Store
	Repos   Repos
	TempDir string
	Now     func() time.Time
	// HTTP fetches the parts of an import from another Hagane or a bucket:
	// an egress client. Seal opens its credentials. Without both, such an
	// import fails.
	HTTP     *http.Client
	Seal     secrets.Sealer
	Insecure bool
}

// Importer runs imports.
type Importer struct{ o ImportOptions }

// NewImporter makes an Importer.
func NewImporter(o ImportOptions) *Importer {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Importer{o}
}

// Run imports until ctx ends, looking for work every so often.
func (m *Importer) Run(ctx context.Context, every time.Duration) {
	for ctx.Err() == nil {
		worked, err := m.Once(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("org import", "err", err)
		}
		if worked {
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(every):
		}
	}
}

type imp struct {
	m              *Importer
	id, lease, oid uuid.UUID
	eid, by        uuid.UUID
	org            string
	units          []string
	done, attempts int
	dir            string
	manifest       Manifest
	counts         map[string]int64
	left           map[string]leftOut
}

type leftOut = LeftOut

// Once does the work of one import, if one is due, and says whether there
// was one. A failure is recorded on its row.
func (m *Importer) Once(ctx context.Context) (bool, error) {
	j := &imp{m: m}
	var units, manifest []byte
	var by *uuid.UUID
	var same bool
	err := m.o.Pool.QueryRow(ctx, `SELECT id, lease, org_id, enterprise_id, org, requested_by, units, units_done, attempts, same, manifest
		FROM hagane_org_import_claim($1, $2)`, m.o.Now(), lease).
		Scan(&j.id, &j.lease, &j.oid, &j.eid, &j.org, &by, &units, &j.done, &j.attempts, &same, &manifest)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if by != nil {
		j.by = *by
	}
	if units != nil {
		if err := json.Unmarshal(units, &j.units); err != nil {
			return true, err
		}
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go j.hold(ctx, stop)
	err = j.work(ctx)
	if j.dir != "" {
		_ = os.RemoveAll(j.dir)
	}
	if err == nil {
		return true, nil
	}
	if errors.Is(context.Cause(ctx), errLost) || errors.Is(err, errLost) {
		return true, nil
	}
	var again *time.Time
	if f := (fatal{}); !errors.As(err, &f) && j.attempts < attempts {
		t := m.o.Now().Add(time.Duration(j.attempts*j.attempts) * time.Minute)
		again = &t
	}
	slog.Warn("org import failed", "import", j.id, "org", j.org, "attempt", j.attempts, "again", again != nil, "err", err)
	_, rerr := m.o.Pool.Exec(context.WithoutCancel(ctx), `SELECT hagane_org_import_release($1, $2, $3, $4)`, j.id, j.lease, err.Error(), again)
	return true, rerr
}

func (j *imp) hold(ctx context.Context, stop context.CancelCauseFunc) {
	t := time.NewTicker(lease / 3)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			var held bool
			err := j.m.o.Pool.QueryRow(ctx, `SELECT hagane_org_import_renew($1, $2, $3)`, j.id, j.lease, j.m.o.Now().Add(lease)).Scan(&held)
			if err == nil && !held {
				stop(errLost)
				return
			}
		}
	}
}

func (j *imp) work(ctx context.Context) error {
	if err := j.fetch(ctx); err != nil {
		return err
	}
	if err := j.gather(ctx); err != nil {
		return err
	}
	if j.units == nil {
		units := []string{"people", "org"}
		repos, err := filepath.Glob(filepath.Join(j.dir, "repos", "*", "repo.json"))
		if err != nil {
			return err
		}
		for _, r := range repos {
			units = append(units, "repo:"+filepath.Base(filepath.Dir(r)))
		}
		slices.Sort(units[2:])
		units = append(units, "projects", "chat", "security", "audit", "finish")
		m, _ := json.Marshal(j.manifest)
		u, _ := json.Marshal(units)
		var got []byte
		if err := j.m.o.Pool.QueryRow(ctx, `SELECT hagane_org_import_plan($1, $2, $3, $4)`, j.id, j.lease, m, u).Scan(&got); err != nil {
			return err
		}
		if got == nil {
			return errLost
		}
		if err := json.Unmarshal(got, &j.units); err != nil {
			return err
		}
	}
	for n := j.done + 1; n <= len(j.units); n++ {
		if err := j.unit(ctx, n, j.units[n-1]); err != nil {
			return fmt.Errorf("%s: %w", j.units[n-1], err)
		}
	}
	return nil
}

// gather unpacks every part into one directory and checks each file
// against the manifest.
func (j *imp) gather(ctx context.Context) error {
	dir, err := os.MkdirTemp(j.m.o.TempDir, "import-")
	if err != nil {
		return err
	}
	j.dir = dir
	rows, err := j.m.o.Pool.Query(ctx, `SELECT n, key, size, sha256 FROM hagane_org_import_parts($1)`, j.id)
	if err != nil {
		return err
	}
	type part struct {
		n        int
		key, sum string
		size     int64
	}
	parts, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (part, error) {
		var p part
		return p, r.Scan(&p.n, &p.key, &p.size, &p.sum)
	})
	if err != nil {
		return err
	}
	for _, p := range parts {
		if err := j.unpack(ctx, p.key, p.size, p.sum); err != nil {
			return fmt.Errorf("part %d: %w", p.n, err)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json")) // #nosec G304 -- a fixed name in the import's own work directory
	if errors.Is(err, os.ErrNotExist) {
		return fatal{errors.New("the parts have no manifest.json: is every part here?")}
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &j.manifest); err != nil {
		return fatal{fmt.Errorf("manifest.json: %w", err)}
	}
	if j.manifest.Format != Format || j.manifest.Version != Version {
		return fatal{fmt.Errorf("this is %s version %d; Hagane imports %s version %d", j.manifest.Format, j.manifest.Version, Format, Version)}
	}
	if j.manifest.Kind == KindDirect {
		return fatal{errors.New("this is a legal hold's export of direct conversations, which no org imports")}
	}
	if j.manifest.Parts != len(parts) {
		return fatal{fmt.Errorf("the export has %d parts, and %d are here", j.manifest.Parts, len(parts))}
	}
	for _, f := range j.manifest.Files {
		if !filepath.IsLocal(filepath.FromSlash(f.Path)) {
			return fatal{fmt.Errorf("the manifest names %q, outside the export", f.Path)}
		}
		sum, size, err := hashFile(filepath.Join(dir, filepath.FromSlash(f.Path)))
		if err != nil {
			return fatal{fmt.Errorf("%s: %w", f.Path, err)}
		}
		if sum != f.SHA256 || size != f.Size {
			return fatal{fmt.Errorf("%s isn't as the manifest says", f.Path)}
		}
	}
	return nil
}

func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p) // #nosec G304 -- a manifest path checked local to the work directory
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

func (j *imp) unpack(ctx context.Context, key string, size int64, sum string) error {
	rc, err := j.m.o.Blobs.Get(ctx, key)
	if err != nil {
		return err
	}
	defer rc.Close()
	h := sha256.New()
	cr := &countReader{r: io.TeeReader(rc, h)}
	tr := tar.NewReader(cr)
	left := size
	for {
		hd, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fatal{err}
		}
		if hd.Typeflag != tar.TypeReg {
			continue
		}
		name := path.Clean(hd.Name)
		if name != hd.Name || strings.HasPrefix(name, "../") || path.IsAbs(name) || name == ".." {
			return fatal{fmt.Errorf("a part holds %q", hd.Name)}
		}
		p := filepath.Join(j.dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- name is checked above to stay inside the work directory
		if err != nil {
			return fatal{fmt.Errorf("%s: %w", name, err)}
		}
		// The part isn't compressed, so what it holds is no more than it
		// is; a sparse entry that says otherwise is refused.
		if hd.Size > left {
			_ = f.Close()
			return fatal{fmt.Errorf("a part holds %q, larger than the part", hd.Name)}
		}
		left -= hd.Size
		_, err = io.CopyN(f, tr, hd.Size)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	if _, err := io.Copy(io.Discard, cr); err != nil {
		return err
	}
	if cr.n != size || hex.EncodeToString(h.Sum(nil)) != sum {
		return fatal{errors.New("it isn't as it was when it was stored")}
	}
	return nil
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// unit writes unit n, and records it done, in one transaction.
func (j *imp) unit(ctx context.Context, n int, u string) error {
	j.counts, j.left = map[string]int64{}, map[string]leftOut{}
	var repo *repoState
	if name, ok := strings.CutPrefix(u, "repo:"); ok {
		r, err := j.git(ctx, name)
		if err != nil {
			return err
		}
		repo = r
	}
	tx, err := j.m.o.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	switch {
	case u == "people":
		err = j.people(ctx, tx)
	case u == "org":
		err = j.orgUnit(ctx, tx)
	case u == "projects":
		err = j.projects(ctx, tx)
	case u == "chat":
		err = j.chat(ctx, tx)
	case u == "security":
		err = j.security(ctx, tx)
	case u == "audit":
		err = j.audit(ctx, tx)
	case u == "finish":
		err = j.finish(ctx, tx)
	case repo != nil:
		err = j.repoUnit(ctx, tx, repo)
	default:
		err = fatal{fmt.Errorf("unit %q", u)}
	}
	if err != nil {
		return err
	}
	if u != "finish" {
		c, _ := json.Marshal(j.counts)
		l, _ := json.Marshal(j.left)
		var held bool
		if err := tx.QueryRow(ctx, `SELECT hagane_org_import_unit($1, $2, $3, $4, $5)`, j.id, j.lease, n, c, l).Scan(&held); err != nil {
			return err
		}
		if !held {
			return errLost
		}
	}
	return tx.Commit(ctx)
}

// records calls fn with the records of a JSON Lines file, in batches, and
// says how many there were. A file that isn't there has none.
func (j *imp) records(rel string, fn func(batch []json.RawMessage) error) (int64, error) {
	f, err := os.Open(filepath.Join(j.dir, filepath.FromSlash(rel)))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 256<<20)
	var batch []json.RawMessage
	var n int64
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		batch = append(batch, json.RawMessage(slices.Clone(sc.Bytes())))
		n++
		if len(batch) == 500 {
			if err := fn(batch); err != nil {
				return n, err
			}
			batch = batch[:0]
		}
	}
	if err := sc.Err(); err != nil {
		return n, err
	}
	if len(batch) > 0 {
		return n, fn(batch)
	}
	return n, nil
}

// call writes a file's records with one of the import's writers: org-wide
// (rid nil) or a repo's.
func (j *imp) call(ctx context.Context, tx pgx.Tx, rel, fn string, rid *uuid.UUID) error {
	n, err := j.records(rel, func(batch []json.RawMessage) error {
		b, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		if rid == nil {
			_, err = tx.Exec(ctx, `SELECT hagane_org_import_`+fn+`($1, $2)`, j.id, b)
		} else {
			_, err = tx.Exec(ctx, `SELECT hagane_org_import_`+fn+`($1, $2, $3)`, j.id, *rid, b)
		}
		return err
	})
	if n > 0 {
		j.counts[strings.TrimSuffix(path.Base(rel), ".jsonl")] += n
	}
	return err
}

// put writes a file's records with a writer that says what it left out,
// as {kind: {count, why}}; args come before the records, and the records
// are counted as kind.
func (j *imp) put(ctx context.Context, tx pgx.Tx, rel, fn, kind string, args ...any) error {
	ph := make([]string, len(args)+2)
	for i := range ph {
		ph[i] = "$" + strconv.Itoa(i+1)
	}
	q := `SELECT hagane_org_import_` + fn + `(` + strings.Join(ph, ", ") + `)`
	n, err := j.records(rel, func(batch []json.RawMessage) error {
		b, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		var left []byte
		if err := tx.QueryRow(ctx, q, append(append([]any{j.id}, args...), b)...).Scan(&left); err != nil {
			return err
		}
		return j.leftFrom(left)
	})
	if n > 0 {
		j.counts[kind] += n
	}
	return err
}

// leftFrom adds a writer's left-out records to the unit's.
func (j *imp) leftFrom(b []byte) error {
	var m map[string]leftOut
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	for k, v := range m {
		l := j.left[k]
		l.Count += v.Count
		l.Why = v.Why
		j.left[k] = l
	}
	return nil
}

// leaveFile leaves out every record of a file, for why.
func (j *imp) leaveFile(rel, kind, why string) error {
	n, err := j.records(rel, func([]json.RawMessage) error { return nil })
	if err != nil || n == 0 {
		return err
	}
	l := j.left[kind]
	l.Count += n
	l.Why = why
	j.left[kind] = l
	return nil
}

// Why each kind that has no home here is left out.
const (
	whySecrets    = "a secret's value never leaves Hagane; set it again"
	whyRunners    = "a runner registers itself again, with a token of this Hagane's"
	whyAgentTasks = "an agent task ran where it was asked for; it isn't run again"
	whyDeployKeys = "a deploy key is registered with Git storage, and a key opens one repo; add it again"
	whyFreezes    = "a freeze is decided here, not brought in"
	whyRuns       = "Actions runs are the history of the runners that ran them, and aren't brought in"
	whyArtifacts  = "artifacts belong to runs, which aren't brought in"
	whyPackages   = "packages are pushed to this Hagane's registry again"
)

func (j *imp) people(ctx context.Context, tx pgx.Tx) error {
	if err := j.call(ctx, tx, "roles.jsonl", "roles", nil); err != nil {
		return err
	}
	return j.call(ctx, tx, "members.jsonl", "members", nil)
}

func (j *imp) orgUnit(ctx context.Context, tx pgx.Tx) error {
	// What the export itself left out, as Slack's and Jira's connections.
	for k, v := range j.manifest.LeftOut {
		l := j.left[k]
		l.Count += v.Count
		l.Why = v.Why
		j.left[k] = l
	}
	b, err := os.ReadFile(filepath.Join(j.dir, "org.json"))
	if err != nil {
		return fatal{fmt.Errorf("org.json: %w", err)}
	}
	if _, err := tx.Exec(ctx, `SELECT hagane_org_import_org($1, $2)`, j.id, b); err != nil {
		return err
	}
	if err := j.call(ctx, tx, "teams.jsonl", "teams", nil); err != nil {
		return err
	}
	// Before any repo, which takes the org's labels as it's made.
	if err := j.put(ctx, tx, "labels.jsonl", "org_labels", "org_labels"); err != nil {
		return err
	}
	if err := j.put(ctx, tx, "cadences.jsonl", "cadences", "cadences"); err != nil {
		return err
	}
	if err := j.settings(ctx, tx, "", nil); err != nil {
		return err
	}
	img, err := os.ReadFile(filepath.Join(j.dir, "avatar"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT hagane_org_import_avatar($1, $2)`, j.id, img); err != nil {
		return err
	}
	j.counts["avatar"]++
	return nil
}

// settings are what the org and each repo have alike: rid nil is the
// org's own, at the top; a repo's are in dir.
func (j *imp) settings(ctx context.Context, tx pgx.Tx, dir string, rid *uuid.UUID) error {
	for _, k := range []string{"variables", "webhooks", "rulesets", "autolinks", "agent_hidden_paths"} {
		if err := j.put(ctx, tx, dir+k+".jsonl", k, k, rid); err != nil {
			return err
		}
	}
	if err := j.leaveFile(dir+"secrets.jsonl", "secrets", whySecrets); err != nil {
		return err
	}
	return j.leaveFile(dir+"runners.jsonl", "runners", whyRunners)
}

type repoState struct {
	name string
	id   uuid.UUID
	j    []byte
}

// git makes the repo, closed, and brings its history, once.
func (j *imp) git(ctx context.Context, name string) (*repoState, error) {
	dir := "repos/" + name + "/"
	b, err := os.ReadFile(filepath.Join(j.dir, filepath.FromSlash(dir+"repo.json")))
	if err != nil {
		return nil, fatal{err}
	}
	var r repoState
	r.name, r.j = name, b
	var gid *int64
	var done bool
	var gitdbOrg string
	if err := j.m.o.Pool.QueryRow(ctx, `SELECT repo_id, gitdb_id, git_done, gitdb_org FROM hagane_org_import_repo($1, $2)`, j.id, b).
		Scan(&r.id, &gid, &done, &gitdbOrg); err != nil {
		return nil, err
	}
	if done {
		return &r, nil
	}
	var meta struct {
		Branch string `json:"default_branch"`
	}
	_ = json.Unmarshal(b, &meta)
	var have int64
	if gid != nil {
		have = *gid
	}
	g, err := j.m.o.Repos.Make(ctx, r.id, gitdbOrg, name, have)
	if err != nil {
		return nil, err
	}
	if gid == nil {
		if _, err := j.m.o.Pool.Exec(ctx, `SELECT hagane_org_import_made($1, $2, $3)`, j.id, r.id, g); err != nil {
			return nil, err
		}
	}
	var gen int64
	f, err := os.Open(filepath.Join(j.dir, filepath.FromSlash(dir+"git.bundle")))
	switch {
	case errors.Is(err, os.ErrNotExist):
		// No refs: an empty repo.
	case err != nil:
		return nil, err
	default:
		gen, err = j.m.o.Repos.Load(ctx, r.id, g, f, meta.Branch)
		_ = f.Close() // read only: Load has said how the read went
		if err != nil {
			return nil, err
		}
	}
	if err := j.wiki(ctx, dir, &r, gitdbOrg); err != nil {
		return nil, err
	}
	if _, err := j.m.o.Pool.Exec(ctx, `SELECT hagane_org_import_git($1, $2, $3)`, j.id, r.id, gen); err != nil {
		return nil, err
	}
	return &r, nil
}

// wiki makes the repo's wiki, as gitdb imports a repo, and brings its
// history, when the export has one.
func (j *imp) wiki(ctx context.Context, dir string, r *repoState, gitdbOrg string) error {
	f, err := os.Open(filepath.Join(j.dir, filepath.FromSlash(dir+"wiki.bundle")))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	var gid *int64
	if err := j.m.o.Pool.QueryRow(ctx, `SELECT hagane_org_import_wiki($1, $2)`, j.id, r.id).Scan(&gid); err != nil {
		return err
	}
	var have int64
	if gid != nil {
		have = *gid
	}
	g, err := j.m.o.Repos.MakeWiki(ctx, r.id, gitdbOrg, r.name, have)
	if err != nil {
		return err
	}
	if gid == nil {
		if _, err := j.m.o.Pool.Exec(ctx, `SELECT hagane_org_import_wiki_made($1, $2, $3)`, j.id, r.id, g); err != nil {
			return err
		}
	}
	return j.m.o.Repos.LoadWiki(ctx, r.id, g, f)
}

// repoKinds are a repo's record files, in the order they're written: what
// a record links to comes before it.
var repoKinds = []string{"labels", "milestones", "issues", "comments", "edits", "events", "reviews", "review_comments", "refs", "reactions",
	"releases", "pins", "forwards", "estimates", "time_entries"}

// repoSettings are the rest of a repo's files that are brought in.
var repoSettings = []string{"environments", "statuses", "checks", "workflows", "trusted", "mirrors"}

func (j *imp) repoUnit(ctx context.Context, tx pgx.Tx, r *repoState) error {
	dir := "repos/" + r.name + "/"
	for _, k := range repoKinds {
		if err := j.call(ctx, tx, dir+k+".jsonl", k, &r.id); err != nil {
			return err
		}
	}
	if err := j.files(ctx, tx, dir, r.id); err != nil {
		return err
	}
	// Evidence links to the attachments its Markdown names, so after them.
	if err := j.call(ctx, tx, dir+"evidence.jsonl", "evidence", &r.id); err != nil {
		return err
	}
	if err := j.settings(ctx, tx, dir, &r.id); err != nil {
		return err
	}
	for _, k := range repoSettings {
		if err := j.put(ctx, tx, dir+k+".jsonl", k, k, r.id); err != nil {
			return err
		}
	}
	for _, k := range []struct{ kind, why string }{
		{"deploy_keys", whyDeployKeys}, {"agent_tasks", whyAgentTasks}, {"runs", whyRuns}, {"artifacts", whyArtifacts}, {"packages", whyPackages},
	} {
		if err := j.leaveFile(dir+k.kind+".jsonl", k.kind, k.why); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `SELECT hagane_org_import_grants($1, $2, $3)`, j.id, r.id, r.j); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT hagane_org_import_repo_settings($1, $2, $3)`, j.id, r.id, r.j); err != nil {
		return err
	}
	j.counts["repos"]++
	return nil
}

// files stores the repo's files under keys of their own, and writes their
// records with where each is.
func (j *imp) files(ctx context.Context, tx pgx.Tx, dir string, rid uuid.UUID) error {
	for _, k := range []struct{ kind, field, prefix string }{
		{"assets", "sha256", "releases/" + rid.String() + "/"},
		{"attachments", "sha256", "attachments/" + rid.String() + "/"},
		{"lfs", "oid", "lfs/" + j.eid.String() + "/"},
	} {
		var out []json.RawMessage
		_, err := j.records(dir+k.kind+".jsonl", func(batch []json.RawMessage) error {
			for _, b := range batch {
				var v map[string]any
				if err := decode(b, &v); err != nil {
					return err
				}
				sum, _ := v[k.field].(string)
				var has bool
				if k.kind == "lfs" {
					if err := tx.QueryRow(ctx, `SELECT hagane_org_import_has_lfs($1, $2)`, j.id, sum).Scan(&has); err != nil {
						return err
					}
				}
				if has {
					v["blob_key"] = "" // the enterprise's own object, linked
				} else if key, ok, err := j.store(ctx, k.prefix, sum); err != nil {
					return err
				} else if ok {
					v["blob_key"] = key
				} else {
					j.leave(k.kind, "its file wasn't in the export")
					continue
				}
				nb, err := json.Marshal(v)
				if err != nil {
					return err
				}
				out = append(out, nb)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if len(out) == 0 {
			continue
		}
		b, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT hagane_org_import_`+k.kind+`($1, $2, $3)`, j.id, rid, b); err != nil {
			return err
		}
		j.counts[k.kind] += int64(len(out))
	}
	return nil
}

// store puts a file of the export's blobs in storage, under prefix.
func (j *imp) store(ctx context.Context, prefix, sum string) (string, bool, error) {
	if len(sum) != 64 || strings.Trim(sum, "0123456789abcdef") != "" {
		return "", false, nil
	}
	f, err := os.Open(filepath.Join(j.dir, "blobs", "sha256", sum)) // #nosec G304 -- sum is checked above to be 64 hex digits
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	key := prefix + uuid.NewString()
	// Under the org's own key, if its enterprise has one; LFS files are
	// the enterprise's.
	sctx := secrets.ForOrg(ctx, j.oid)
	if strings.HasPrefix(prefix, "lfs/") {
		sctx = secrets.ForEnterprise(ctx, j.eid)
	}
	if err := j.m.o.Blobs.Put(sctx, key, f, st.Size()); err != nil {
		return "", false, err
	}
	return key, true, nil
}

func (j *imp) leave(kind, why string) {
	l := j.left[kind]
	l.Count++
	l.Why = why
	j.left[kind] = l
}

// projects writes the org's projects, by number: each with its fields,
// then its items and views, then its workflows, which would otherwise
// set the items' values as they came.
func (j *imp) projects(ctx context.Context, tx pgx.Tx) error {
	dirs, err := filepath.Glob(filepath.Join(j.dir, "projects", "*", "project.json"))
	if err != nil {
		return err
	}
	type project struct {
		n   int64
		dir string
	}
	var all []project
	for _, d := range dirs {
		n, err := strconv.ParseInt(filepath.Base(filepath.Dir(d)), 10, 64)
		if err != nil {
			return fatal{fmt.Errorf("%s: not a project's number", d)}
		}
		all = append(all, project{n, "projects/" + strconv.FormatInt(n, 10) + "/"})
	}
	slices.SortFunc(all, func(a, b project) int { return int(a.n - b.n) })
	for _, p := range all {
		b, err := os.ReadFile(filepath.Join(j.dir, filepath.FromSlash(p.dir+"project.json")))
		if err != nil {
			return err
		}
		var pid uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT hagane_org_import_project($1, $2)`, j.id, b).Scan(&pid); err != nil {
			return err
		}
		j.counts["projects"]++
		if err := j.put(ctx, tx, p.dir+"items.jsonl", "project_items", "project_items", pid); err != nil {
			return err
		}
		if err := j.put(ctx, tx, p.dir+"views.jsonl", "project_views", "project_views", pid); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT hagane_org_import_project_workflows($1, $2)`, j.id, b); err != nil {
			return err
		}
	}
	return nil
}

// chat writes the org's channels and threads, their messages, and their
// files, stored as a conversation's are.
func (j *imp) chat(ctx context.Context, tx pgx.Tx) error {
	if err := j.put(ctx, tx, "chat/conversations.jsonl", "conversations", "conversations"); err != nil {
		return err
	}
	var ids []uuid.UUID
	if _, err := j.records("chat/conversations.jsonl", func(batch []json.RawMessage) error {
		for _, b := range batch {
			var c struct {
				ID uuid.UUID `json:"id"`
			}
			if err := json.Unmarshal(b, &c); err != nil {
				return fatal{fmt.Errorf("chat/conversations.jsonl: %w", err)}
			}
			ids = append(ids, c.ID)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, id := range ids {
		if err := j.put(ctx, tx, "chat/"+id.String()+"/messages.jsonl", "messages", "messages", id); err != nil {
			return err
		}
	}
	var out []json.RawMessage
	if _, err := j.records("chat/attachments.jsonl", func(batch []json.RawMessage) error {
		for _, b := range batch {
			var v map[string]any
			if err := decode(b, &v); err != nil {
				return err
			}
			old, _ := v["conversation"].(string)
			ov, err := uuid.Parse(old)
			if err != nil {
				j.leave("chat_attachments", "its conversation isn't in the export")
				continue
			}
			var cid *uuid.UUID
			if err := tx.QueryRow(ctx, `SELECT hagane_org_import_conversation($1, $2)`, j.id, ov).Scan(&cid); err != nil {
				return err
			}
			if cid == nil {
				j.leave("chat_attachments", "its conversation isn't brought in")
				continue
			}
			sum, _ := v["sha256"].(string)
			key, ok, err := j.store(ctx, "attachments/chat/"+cid.String()+"/", sum)
			if err != nil {
				return err
			}
			if !ok {
				j.leave("chat_attachments", "its file wasn't in the export")
				continue
			}
			v["blob_key"] = key
			nb, err := json.Marshal(v)
			if err != nil {
				return err
			}
			out = append(out, nb)
		}
		return nil
	}); err != nil {
		return err
	}
	if len(out) == 0 {
		return nil
	}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	var left []byte
	if err := tx.QueryRow(ctx, `SELECT hagane_org_import_chat_attachments($1, $2)`, j.id, b).Scan(&left); err != nil {
		return err
	}
	j.counts["chat_attachments"] += int64(len(out))
	return j.leftFrom(left)
}

// security writes the org's findings; its freezes are this Hagane's to
// decide.
func (j *imp) security(ctx context.Context, tx pgx.Tx) error {
	if err := j.put(ctx, tx, "security/findings.jsonl", "findings", "findings"); err != nil {
		return err
	}
	return j.leaveFile("security/freezes.jsonl", "freezes", whyFreezes)
}

// audit keeps the export's audit log, and what proves it, as evidence:
// apart from this org's own log, and never replayed into it.
func (j *imp) audit(ctx context.Context, tx pgx.Tx) error {
	if err := j.put(ctx, tx, "audit/records.jsonl", "audit", "audit_records"); err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(j.dir, "audit", "chain.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `SELECT hagane_org_import_audit_chain($1, $2)`, j.id, b)
	return err
}

func (j *imp) finish(ctx context.Context, tx pgx.Tx) error {
	var done bool
	if err := tx.QueryRow(ctx, `SELECT hagane_org_import_finish($1, $2, $3)`, j.id, j.lease, j.m.o.Now()).Scan(&done); err != nil {
		return err
	}
	if !done {
		return errLost
	}
	return nil
}

// fetch brings an import's parts from where they are, another Hagane or a
// bucket, into storage, as if uploaded: those fetched before are kept.
func (j *imp) fetch(ctx context.Context) error {
	var src Source
	var listed []byte
	err := j.m.o.Pool.QueryRow(ctx, `SELECT kind, url, org, export_id, endpoint, region, path_style, access_key, secret, parts
		FROM hagane_org_import_source($1)`, j.id).
		Scan(&src.Kind, &src.URL, &src.Org, &src.ExportID, &src.Endpoint, &src.Region, &src.PathStyle, &src.AccessKey, &src.Secret, &listed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var parts []SourcePart
	if err := json.Unmarshal(listed, &parts); err != nil {
		return err
	}
	rows, err := j.m.o.Pool.Query(ctx, `SELECT n FROM hagane_org_import_parts($1)`, j.id)
	if err != nil {
		return err
	}
	have, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return err
	}
	parts = slices.DeleteFunc(parts, func(p SourcePart) bool { return slices.Contains(have, int32(p.N)) }) // #nosec G115 -- N is 1 to len(parts), checked when the source listed them
	if len(parts) == 0 {
		return nil
	}
	if src.Secret == "" {
		return fatal{errors.New("the source's credentials are gone")}
	}
	if j.m.o.HTTP == nil || j.m.o.Seal == nil {
		return fatal{errors.New("this Hagane isn't set up to fetch an export from elsewhere")}
	}
	if src.Secret, err = j.m.o.Seal.Open(ctx, src.Secret, secrets.AAD("org_import_sources", "secret", j.id.String())); err != nil {
		return fmt.Errorf("the source's credentials: %w", err)
	}
	var bucket *blobstore.S3
	if src.Kind == "bucket" {
		if bucket, err = OpenBucket(ctx, j.m.o.HTTP, src, j.m.o.Insecure); err != nil {
			return fatal{err}
		}
	}
	for _, p := range parts {
		if err := j.fetchPart(ctx, src, bucket, p); err != nil {
			return fmt.Errorf("fetching part %d: %w", p.N, err)
		}
	}
	return nil
}

func (j *imp) fetchPart(ctx context.Context, src Source, bucket *blobstore.S3, p SourcePart) error {
	rc, err := src.open(ctx, j.m.o.HTTP, bucket, p)
	if errors.Is(err, errFetch) {
		return fatal{err}
	}
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	key := "imports/" + j.oid.String() + "/" + j.id.String() + "/" + uuid.NewString() + ".tar"
	h := sha256.New()
	c := &countReader{r: io.TeeReader(io.LimitReader(rc, p.Size), h)}
	if err := j.m.o.Blobs.Put(secrets.ForOrg(ctx, j.oid), key, c, p.Size); err != nil {
		return err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	drop := func() { _ = j.m.o.Blobs.Delete(context.WithoutCancel(ctx), key) }
	if c.n != p.Size || p.SHA256 != "" && sum != p.SHA256 {
		drop()
		return errors.New("it isn't as the source listed it")
	}
	var ok bool
	if err := j.m.o.Pool.QueryRow(ctx, `SELECT hagane_org_import_fetched($1, $2, $3, $4, $5, $6, $7)`,
		j.id, j.lease, p.N, key, p.Size, sum, j.m.o.Now()).Scan(&ok); err != nil {
		drop()
		return err
	}
	if !ok {
		drop()
		return errLost
	}
	return nil
}
