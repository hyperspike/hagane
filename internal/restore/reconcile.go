package restore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/blobstore"
)

// GitRepo is a repo as gitdb lists it.
type GitRepo struct {
	ID int64
	// Path is "org/name".
	Path string
	// WikiOf is the repo a wiki belongs to; it follows that repo.
	WikiOf int64
	// Restorable, for a deleted one: it can still be brought back.
	Restorable bool
}

// Gitdb is what reconcile reads from gitdb and settles there.
type Gitdb interface {
	Orgs(ctx context.Context) ([]string, error)
	Repos(ctx context.Context, org string) ([]GitRepo, error)
	DeletedRepos(ctx context.Context, org string) ([]GitRepo, error)
	// DeleteRepo deletes a repo with gitdb's grace.
	DeleteRepo(ctx context.Context, id int64) error
	RestoreRepo(ctx context.Context, path string, id int64) error
	// Refs are a repo's refs under prefix, by full name.
	Refs(ctx context.Context, id int64, prefix string) (map[string]string, error)
	HasCommit(ctx context.Context, id int64, sha string) (bool, error)
	// What a replayed security decision also does in gitdb.
	RevokeSSHKey(ctx context.Context, id int64) error
	DisableSSHCA(ctx context.Context, id int64) error
	PurgeRepo(ctx context.Context, id int64) error
	EraseUser(ctx context.Context, id int64) error
	EraseOrg(ctx context.Context, org string) error
}

// Keys are signing keys reconcile retires, every one, so that no token
// signed after the cut still verifies (issuer.Issuer).
type Keys interface {
	RetireAll(ctx context.Context) error
	Backend() string
}

// Valkey is the cache reconcile empties.
type Valkey interface {
	DeletePrefix(ctx context.Context, prefix string) (int64, error)
}

// Options configure Reconcile.
type Options struct {
	// Cut is the cut the databases were restored to.
	Cut string
	// Pool is Hagane's database, restored.
	Pool *pgxpool.Pool
	// Signals and Graph are the signals and code graph databases, nil
	// when there are none.
	Signals, Graph *pgxpool.Pool
	// Git is gitdb, nil with the fake (tests).
	Git Gitdb
	// Blobs is the blob store, nil when there is none.
	Blobs blobstore.Lister
	// Valkey, nil when there is none.
	Valkey Valkey
	// Bucket is the anchor bucket, nil when there is none.
	Bucket Bucket
	// Tail is what save-tail kept, nil when it couldn't be saved.
	Tail *Tail
	// TailLocation says where it came from, for the record.
	TailLocation string
	// Keys are the issuers whose keys are all retired, by name.
	Keys map[string]Keys
	// Gap is how far counters jump with no tail (default 1,000,000).
	Gap int64
	// DryRun finds and reports, and changes nothing.
	DryRun bool
	Now    func() time.Time
}

// Report is what reconcile found and did.
type Report struct {
	Cut      string    `json:"cut"`
	DryRun   bool      `json:"dry_run"`
	Started  time.Time `json:"started_at"`
	Finished time.Time `json:"finished_at"`
	Tail     string    `json:"tail"`
	Steps    []*Step   `json:"steps"`
}

// Step is one of reconcile's checks.
type Step struct {
	Name string `json:"name"`
	// Found and Did are what it found and what it did about it, a line
	// each; Counts, how many of each there were when the lines are cut
	// short.
	Found  []string       `json:"found,omitempty"`
	Did    []string       `json:"did,omitempty"`
	Counts map[string]int `json:"counts,omitempty"`
	Error  string         `json:"error,omitempty"`
}

// maxLines is how many lines of each kind a step keeps.
const maxLines = 200

func (s *Step) found(kind, f string, a ...any) { s.line(&s.Found, "found "+kind, f, a...) }
func (s *Step) did(kind, f string, a ...any)   { s.line(&s.Did, "did "+kind, f, a...) }

// count adds n to a kind's count, with no line.
func (s *Step) count(kind string, n int) {
	if s.Counts == nil {
		s.Counts = map[string]int{}
	}
	s.Counts[kind] += n
}

func (s *Step) line(to *[]string, kind, f string, a ...any) {
	s.count(kind, 1)
	if s.Counts[kind] <= maxLines {
		*to = append(*to, fmt.Sprintf(f, a...))
	}
}

// Failed says whether any step failed.
func (r *Report) Failed() bool {
	return slices.ContainsFunc(r.Steps, func(s *Step) bool { return s.Error != "" })
}

type reconciler struct {
	o   Options
	now time.Time
	// cutAt is when the cut was made.
	cutAt time.Time
	// repos are Hagane's, live ones, by gitdb id.
	repos map[int64]haganeRepo
	// tail is the saved tail's audit records, nil without one.
	tail []Record
	// heads are each enterprise's chain head at the cut, by id, once
	// chainStep has read them.
	heads map[string]int64
}

type haganeRepo struct {
	ID          string
	Path        string
	Deleted     bool
	Incomplete  bool
	GitdbID     int64
	gitdbExists bool
}

// Reconcile settles every disagreement between the restored databases,
// gitdb, the blob store, the graph, search and Valkey, the same way each
// time (docs/design/backup-restore.md §3), and records what it did. It
// goes on past a step that fails, and the report says which.
func Reconcile(ctx context.Context, o Options) (*Report, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	r := &reconciler{o: o, now: o.Now()}
	rep := &Report{Cut: o.Cut, DryRun: o.DryRun, Started: r.now, Tail: o.TailLocation}
	if o.Tail == nil && rep.Tail == "" {
		rep.Tail = "none saved"
	}
	var err error
	if r.cutAt, err = CutTime(ctx, o.Pool, o.Cut); err != nil {
		return nil, err
	}
	var restoreID int64
	if !o.DryRun {
		superseded, err := r.superseded(ctx)
		if err != nil {
			return nil, fmt.Errorf("the bucket's cuts: %w", err)
		}
		if err := o.Pool.QueryRow(ctx, `SELECT hagane_restore_begin($1, $2, $3, $4)`, o.Cut, superseded, rep.Tail, r.now).
			Scan(&restoreID); err != nil {
			return nil, fmt.Errorf("begin: %w", err)
		}
	}
	if o.Gap <= 0 {
		r.o.Gap = DefaultGap
	}
	if o.Tail != nil {
		if r.tail, err = o.Tail.Records(); err != nil {
			return nil, err
		}
	}
	steps := []struct {
		name string
		fn   func(context.Context, *Step) error
	}{
		// Counters first, so nothing written here reuses an id or number.
		{"numbers", r.numbersStep},
		{"audit chain", r.chainStep},
		{"sessions", r.sessionsStep},
		{"signing keys", r.keysStep},
		{"security decisions", r.replayStep},
		{"scim", r.scimStep},
		{"repos", r.reposStep},
		{"pull requests", r.pullsStep},
		{"blobs", r.blobsStep},
		{"code graph", r.graphStep},
		{"search", r.searchStep},
		{"signals", r.signalsStep},
		{"valkey", r.valkeyStep},
	}
	for _, s := range steps {
		st := &Step{Name: s.name}
		if err := s.fn(ctx, st); err != nil {
			st.Error = err.Error()
			slog.ErrorContext(ctx, "restore: reconcile", "step", s.name, "err", err)
		}
		rep.Steps = append(rep.Steps, st)
	}
	rep.Finished = o.Now()
	if !o.DryRun {
		body, err := json.Marshal(rep)
		if err != nil {
			return rep, err
		}
		if _, err := o.Pool.Exec(ctx, `SELECT hagane_restore_done($1, $2, $3, $4)`, restoreID, body, rep.Finished, !rep.Failed()); err != nil {
			return rep, fmt.Errorf("done: %w", err)
		}
	}
	return rep, nil
}

// superseded is the newest cut the bucket has a manifest of: the restore
// makes it and every cut before it, after the one restored to,
// unreachable.
func (r *reconciler) superseded(ctx context.Context) (*time.Time, error) {
	if r.o.Bucket == nil {
		return nil, nil
	}
	t, err := newestManifest(ctx, r.o.Bucket)
	if err != nil || t.IsZero() {
		return nil, err
	}
	return &t, nil
}

func (r *reconciler) loadRepos(ctx context.Context) error {
	if r.repos != nil {
		return nil
	}
	rows, err := r.o.Pool.Query(ctx, `SELECT id::text, gitdb_id, owner, name, deleted, incomplete FROM hagane_restore_repos()`)
	if err != nil {
		return err
	}
	defer rows.Close()
	r.repos = map[int64]haganeRepo{}
	for rows.Next() {
		var (
			h           haganeRepo
			owner, name string
		)
		if err := rows.Scan(&h.ID, &h.GitdbID, &owner, &name, &h.Deleted, &h.Incomplete); err != nil {
			return err
		}
		h.Path = owner + "/" + name
		r.repos[h.GitdbID] = h
	}
	return rows.Err()
}

// reposStep: a repo in gitdb that Hagane doesn't have (made after the
// point) is deleted in gitdb, with its grace; one Hagane has and gitdb
// deleted after the point is brought back; one gitdb lost is marked
// restore_incomplete. Orgs in gitdb that aren't Hagane's are left alone.
func (r *reconciler) reposStep(ctx context.Context, st *Step) error {
	if r.o.Git == nil {
		st.found("skipped", "no gitdb")
		return nil
	}
	if err := r.loadRepos(ctx); err != nil {
		return err
	}
	names := map[string]bool{}
	rows, err := r.o.Pool.Query(ctx, `SELECT n FROM hagane_restore_namespaces() n`)
	if err != nil {
		return err
	}
	ns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, n := range ns {
		names[strings.ToLower(n)] = true
	}
	orgs, err := r.o.Git.Orgs(ctx)
	if err != nil {
		return fmt.Errorf("gitdb orgs: %w", err)
	}
	deleted := map[int64]GitRepo{}
	for _, org := range orgs {
		if !names[strings.ToLower(org)] {
			st.found("other orgs", "gitdb org %s isn't Hagane's: left alone", org)
			continue
		}
		live, err := r.o.Git.Repos(ctx, org)
		if err != nil {
			return fmt.Errorf("gitdb repos of %s: %w", org, err)
		}
		for _, g := range live {
			if g.WikiOf != 0 {
				continue
			}
			h, ok := r.repos[g.ID]
			switch {
			case !ok:
				st.found("unknown repos", "%s (gitdb %d) isn't in Hagane: made after the cut", g.Path, g.ID)
				if !r.o.DryRun {
					if err := r.o.Git.DeleteRepo(ctx, g.ID); err != nil {
						return fmt.Errorf("delete %s: %w", g.Path, err)
					}
					st.did("deleted", "deleted %s in gitdb, within its grace", g.Path)
				}
			case h.Deleted:
				st.found("deleted repos", "%s is deleted in Hagane but not in gitdb", h.Path)
				if !r.o.DryRun {
					if err := r.o.Git.DeleteRepo(ctx, g.ID); err != nil {
						return fmt.Errorf("delete %s: %w", g.Path, err)
					}
					st.did("deleted", "deleted %s in gitdb, within its grace", g.Path)
				}
			default:
				h.gitdbExists = true
				r.repos[g.ID] = h
			}
		}
		gone, err := r.o.Git.DeletedRepos(ctx, org)
		if err != nil {
			return fmt.Errorf("gitdb's deleted repos of %s: %w", org, err)
		}
		for _, g := range gone {
			deleted[g.ID] = g
		}
	}
	for _, id := range sortedIDs(r.repos) {
		h := r.repos[id]
		if h.Deleted || h.gitdbExists {
			continue
		}
		if g, ok := deleted[id]; ok && g.Restorable {
			st.found("restorable", "%s was deleted in gitdb after the cut", h.Path)
			if !r.o.DryRun {
				if err := r.o.Git.RestoreRepo(ctx, h.Path, id); err != nil {
					return fmt.Errorf("restore %s: %w", h.Path, err)
				}
				st.did("restored", "brought %s back in gitdb", h.Path)
			}
			continue
		}
		st.found("missing", "%s (gitdb %d) isn't in gitdb", h.Path, id)
		if !r.o.DryRun && !h.Incomplete {
			if _, err := r.o.Pool.Exec(ctx, `SELECT hagane_restore_mark_repo($1, $2)`, h.ID, r.now); err != nil {
				return err
			}
			st.did("marked", "marked %s restore_incomplete", h.Path)
		}
	}
	return nil
}

func sortedIDs(m map[int64]haganeRepo) []int64 {
	ids := make([]int64, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// pullsStep: an open pull request whose head or base commit gitdb doesn't
// have needs a push, and its author is told.
func (r *reconciler) pullsStep(ctx context.Context, st *Step) error {
	if r.o.Git == nil {
		st.found("skipped", "no gitdb")
		return nil
	}
	rows, err := r.o.Pool.Query(ctx, `SELECT issue_id::text, gitdb_id, number, head_sha, base_sha, marked FROM hagane_restore_pulls()`)
	if err != nil {
		return err
	}
	type pull struct {
		issue         string
		gitdb, number int64
		head, base    string
		marked        bool
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pull, error) {
		var p pull
		err := row.Scan(&p.issue, &p.gitdb, &p.number, &p.head, &p.base, &p.marked)
		return p, err
	})
	if err != nil {
		return err
	}
	if err := r.loadRepos(ctx); err != nil {
		return err
	}
	type commit struct {
		repo int64
		sha  string
	}
	has := map[commit]bool{}
	check := func(repo int64, sha string) (bool, error) {
		if sha == "" {
			return true, nil
		}
		c := commit{repo, sha}
		if v, ok := has[c]; ok {
			return v, nil
		}
		v, err := r.o.Git.HasCommit(ctx, repo, sha)
		if err != nil {
			return false, err
		}
		has[c] = v
		return v, nil
	}
	for _, p := range pulls {
		head, err := check(p.gitdb, p.head)
		if err != nil {
			return fmt.Errorf("%s#%d: %w", r.repos[p.gitdb].Path, p.number, err)
		}
		base, err := check(p.gitdb, p.base)
		if err != nil {
			return fmt.Errorf("%s#%d: %w", r.repos[p.gitdb].Path, p.number, err)
		}
		if head && base {
			continue
		}
		st.found("missing commits", "%s#%d: gitdb lacks its %s", r.repos[p.gitdb].Path, p.number, map[bool]string{true: "base", false: "head"}[head])
		if r.o.DryRun || p.marked {
			continue
		}
		if _, err := r.o.Pool.Exec(ctx, `SELECT hagane_restore_mark_pull($1, $2)`, p.issue, r.now); err != nil {
			return err
		}
		st.did("marked", "marked %s#%d as needing a push, and told its author", r.repos[p.gitdb].Path, p.number)
	}
	return nil
}

// blobsStep: a key no row names, written after the cut, is queued in
// blob_garbage (deleted after the window); a key a row names that the
// store hasn't is listed. With deletes waiting out the window (§4), none
// should be.
func (r *reconciler) blobsStep(ctx context.Context, st *Step) error {
	if r.o.Blobs == nil {
		st.found("skipped", "no blob store")
		return nil
	}
	rows, err := r.o.Pool.Query(ctx, `SELECT key, garbage FROM hagane_restore_blob_keys()`)
	if err != nil {
		return err
	}
	named := map[string]bool{} // key → in blob_garbage
	for rows.Next() {
		var (
			k string
			g bool
		)
		if err := rows.Scan(&k, &g); err != nil {
			rows.Close()
			return err
		}
		named[k] = named[k] || g
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	since := r.cutAt.Add(-Margin)
	seen := map[string]bool{}
	var orphans []string
	older := 0
	err = r.o.Blobs.List(ctx, func(o blobstore.Object) error {
		seen[o.Key] = true
		if _, ok := named[o.Key]; ok {
			return nil
		}
		if o.Modified.Before(since) {
			older++
			return nil
		}
		orphans = append(orphans, o.Key)
		st.found("unnamed", "%s: written after the cut, and no row names it", o.Key)
		return nil
	})
	if err != nil {
		return fmt.Errorf("list: %w", err)
	}
	if older > 0 {
		st.found("older", "%d keys no row names are older than the cut: left alone", older)
	}
	for _, k := range slices.Sorted(mapsKeys(named)) {
		if !named[k] && !seen[k] {
			st.found("missing", "%s: a row names it, and the store hasn't it", k)
		}
	}
	if r.o.DryRun || len(orphans) == 0 {
		return nil
	}
	for chunk := range slices.Chunk(orphans, 1000) {
		var n int64
		if err := r.o.Pool.QueryRow(ctx, `SELECT hagane_restore_garbage($1, $2)`, chunk, r.now).Scan(&n); err != nil {
			return err
		}
		st.count("did queued", int(n))
	}
	st.Did = append(st.Did, fmt.Sprintf("queued %d keys in blob_garbage; they go after the window", st.Counts["did queued"]))
	return nil
}

func mapsKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// graphStep: in each repo that has graphs, a graph whose branch gitdb no
// longer has is dropped, and every branch whose head isn't its graph's
// commit is queued for a build.
func (r *reconciler) graphStep(ctx context.Context, st *Step) error {
	if r.o.Graph == nil || r.o.Git == nil {
		st.found("skipped", "no code graph database, or no gitdb")
		return nil
	}
	if err := r.loadRepos(ctx); err != nil {
		return err
	}
	byID := map[string]haganeRepo{}
	for _, h := range r.repos {
		if !h.Deleted {
			byID[h.ID] = h
		}
	}
	rows, err := r.o.Graph.Query(ctx, `SELECT repo_id::text, ref, head_commit FROM cb_restore_graphs()`)
	if err != nil {
		return err
	}
	graphs := map[string]map[string]string{} // repo → branch → commit
	for rows.Next() {
		var repo, ref, commit string
		if err := rows.Scan(&repo, &ref, &commit); err != nil {
			rows.Close()
			return err
		}
		if _, ok := byID[repo]; !ok || ref == "HEAD" {
			continue
		}
		if graphs[repo] == nil {
			graphs[repo] = map[string]string{}
		}
		graphs[repo][ref] = commit
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	queue := func(h haganeRepo, branch, commit, why string) error {
		st.found("stale", "%s %s: %s", h.Path, branch, why)
		if r.o.DryRun {
			return nil
		}
		if _, err := r.o.Pool.Exec(ctx, `SELECT hagane_restore_graph($1, $2, $3, $4)`, h.ID, branch, commit, r.now); err != nil {
			return err
		}
		st.count("did queued", 1)
		return nil
	}
	for _, repo := range slices.Sorted(mapsKeys(graphs)) {
		h := byID[repo]
		heads, err := r.o.Git.Refs(ctx, h.GitdbID, "refs/heads/")
		if err != nil {
			return fmt.Errorf("%s: %w", h.Path, err)
		}
		for _, branch := range slices.Sorted(mapsKeys(graphs[repo])) {
			commit, ok := heads["refs/heads/"+branch]
			switch {
			case !ok:
				err = queue(h, branch, "", "gitdb has no such branch: drop its graph")
			case commit != graphs[repo][branch]:
				err = queue(h, branch, commit, "gitdb's head isn't the graph's")
			}
			if err != nil {
				return err
			}
		}
		for _, ref := range slices.Sorted(mapsKeys(heads)) {
			branch := strings.TrimPrefix(ref, "refs/heads/")
			if _, ok := graphs[repo][branch]; !ok {
				if err := queue(h, branch, heads[ref], "no graph"); err != nil {
					return err
				}
			}
		}
	}
	if n := st.Counts["did queued"]; n > 0 {
		st.Did = append(st.Did, fmt.Sprintf("queued %d graph builds", n))
	}
	return nil
}

// searchStep: every search replica builds afresh from Postgres.
func (r *reconciler) searchStep(ctx context.Context, st *Step) error {
	st.found("rebuild", "the search index was built from the databases before the restore")
	if r.o.DryRun {
		return nil
	}
	if _, err := r.o.Pool.Exec(ctx, `SELECT hagane_restore_search()`); err != nil {
		return err
	}
	st.did("rebuild", "every search replica builds afresh when it next looks")
	return nil
}

// signalsStep: the tail's signals that the restored signals database
// lacks are written back, with their ids.
func (r *reconciler) signalsStep(ctx context.Context, st *Step) error {
	switch {
	case r.o.Signals == nil:
		st.found("skipped", "no signals database")
		return nil
	case r.o.Tail == nil:
		st.found("no tail", "no tail was saved: the signals after the cut are only in the SIEM's copies")
		return nil
	case r.o.Tail.SignalsError != "":
		st.found("no tail", "the tail has no signals: %s", r.o.Tail.SignalsError)
		return nil
	}
	st.found("tail", "the tail has %d signals from %s on", len(r.o.Tail.Signals), r.o.Tail.Since.Format(time.RFC3339))
	if r.o.DryRun || len(r.o.Tail.Signals) == 0 {
		return nil
	}
	var total int64
	for chunk := range slices.Chunk(r.o.Tail.Signals, 5000) {
		body, err := json.Marshal(chunk)
		if err != nil {
			return err
		}
		var n int64
		if err := signalsWorker(ctx, r.o.Signals, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT signals_restore_insert($1)`, body).Scan(&n)
		}); err != nil {
			return err
		}
		total += n
	}
	st.did("wrote", "wrote back %d signals the restored database lacked", total)
	return nil
}

// valkeyStep: Valkey holds nothing that isn't rebuilt, so it's emptied of
// Hagane's keys. Every process must restart too, for their own caches.
func (r *reconciler) valkeyStep(ctx context.Context, st *Step) error {
	if r.o.Valkey == nil {
		st.found("skipped", "no valkey")
		return nil
	}
	st.found("flush", "Valkey's keys describe the databases before the restore")
	if r.o.DryRun {
		return nil
	}
	n, err := r.o.Valkey.DeletePrefix(ctx, "hagane:")
	if err != nil {
		return err
	}
	st.did("flushed", "deleted %d hagane: keys; restart every Hagane process before it serves", n)
	return nil
}

var errGate = errors.New("restore: this database was restored and not reconciled")
