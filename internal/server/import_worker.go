package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/github"
	"github.com/hyperspike/hagane/internal/importer/gitea"
	"github.com/hyperspike/hagane/internal/importer/gitlab"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The import worker (docs/design/importers.md §3). It takes one repo at a
// time by a lease in Postgres, which it renews while it works, so a killed
// worker's repo is taken over once its lease runs out. Every phase can be
// run again: making the repo finds the one made before, and a fetch brings
// what isn't there yet. What a worker writes, it writes under its lease,
// so one that lost it changes nothing.

const (
	importLease    = 5 * time.Minute
	importTimeout  = 11 * time.Hour // gitdb's most is 12
	importAttempts = 6
	importScanWait = 5 * time.Second
	// importMaxKiB is gitdb's most for a fetch (mirror_max_input_size).
	importMaxKiB = 20 << 20
	// importRefs is about how many refs gitdb takes in a fetch.
	importRefs = 20000
	// importNoBranch is where HEAD is in a repo gitdb has just made, and
	// stays until there is a branch to move it to.
	importNoBranch = "main"
)

// errImportLost ends the work of a worker whose lease went to another, or
// whose import was cancelled.
var errImportLost = errors.New("the lease is lost")

// importFatal is a failure that trying again won't mend.
type importFatal string

func (e importFatal) Error() string { return string(e) }

// importLater is work that can't go on yet, through no failure.
type importLater struct {
	at  time.Time
	why string
}

func (e importLater) Error() string { return e.why }

// RunImports does imports' work, workers at a time, until ctx ends.
func (s *Server) RunImports(ctx context.Context, workers int, every time.Duration) {
	for range workers {
		go func() {
			for ctx.Err() == nil {
				var worked bool
				err := metrics.Run(ctx, "imports", func(ctx context.Context) (err error) { worked, err = s.Import(ctx); return err })
				if err != nil && !errors.Is(err, context.Canceled) {
					slog.Warn("imports", "err", err)
				}
				if worked && err == nil {
					continue
				}
				select {
				case <-ctx.Done():
				case <-time.After(every):
				}
			}
		}()
	}
}

// Import does the work due first, and says whether there was any: a plan,
// a repo as far as it goes, or a credential to remove; or a connection's
// daily check. The work's own failure is recorded on its row, not returned.
func (s *Server) Import(ctx context.Context) (bool, error) {
	git, ok := s.git.(importer.Git)
	if !ok {
		return false, nil
	}
	// People mapped since, a step at a time, so that a long import can't
	// keep them waiting.
	if mapped, err := s.store.Queries().ApplyImportMapping(ctx, db.ApplyImportMappingParams{Lim: 2000, Now: s.now()}); err != nil || mapped {
		return mapped, err
	}
	rows, err := s.store.Queries().ImportClaim(ctx, db.ImportClaimParams{Now: s.now(),
		Lasts: pgtype.Interval{Microseconds: importLease.Microseconds(), Valid: true}})
	if err != nil {
		return false, err
	}
	if len(rows) == 0 {
		return s.checkConnection(ctx)
	}
	j := &importJob{s: s, q: s.store.Queries(), git: git, c: rows[0]}
	return true, j.run(ctx)
}

type importJob struct {
	s   *Server
	q   *db.Queries
	git importer.Git
	c   db.ImportClaimRow
}

func (j *importJob) run(ctx context.Context) error {
	wctx, stop := context.WithCancelCause(AsService(ctx))
	defer stop(nil)
	go j.hold(wctx, stop)
	err := j.work(wctx)
	if errors.Is(context.Cause(wctx), errImportLost) || errors.Is(err, errImportLost) {
		return nil
	}
	rel := db.ImportReleaseParams{ID: j.c.ID, Lease: j.c.Lease, Now: j.s.now(), Counts: true}
	var limited *github.RateLimited
	var later importLater
	again := j.s.now()
	switch {
	case err == nil:
		rel.AgainAt = &again
	case ctx.Err() != nil: // shutting down: another worker goes on at once
		rel.AgainAt, rel.Counts = &again, false
	case errors.As(err, &limited):
		rel.Err, rel.AgainAt, rel.Counts = sourceError(err), &limited.Until, false
	case errors.As(err, &later):
		rel.Err, rel.AgainAt, rel.Counts = later.why, &later.at, false
	case j.active() && (importHopeless(err) || j.c.Attempts >= importAttempts):
		rel.Err = sourceError(err)
	default:
		// A credential to remove is tried for as long as it is there.
		again = again.Add(min(time.Hour, 30*time.Second<<min(7, max(0, j.c.Attempts-1))))
		rel.Err, rel.AgainAt = sourceError(err), &again
	}
	if err != nil && !(errors.As(err, &later) && later.why == "") {
		slog.Warn("import", "source", j.c.Source, "org", j.c.Org, "phase", j.c.Phase, "attempt", j.c.Attempts, "again", rel.AgainAt != nil, "err", err)
	}
	return j.q.ImportRelease(context.WithoutCancel(ctx), rel)
}

// active says whether the repo is still to be planned or brought. One
// that isn't was claimed only to remove its credential.
func (j *importJob) active() bool { return j.c.State == "planning" || j.c.State == "importing" }

// importHopeless says whether trying again would only fail again: the
// source or gitdb said no, rather than nothing.
func importHopeless(err error) bool {
	var f importFatal
	var p *Problem
	if errors.As(err, &f) {
		return true
	}
	if n := github.Status(err); n >= 300 && n < 500 {
		return true
	}
	return errors.As(err, &p) && p.Status >= 400 && p.Status < 500 && !errors.Is(err, ErrRefConflict)
}

// hold renews the lease while the work goes on, and stops it once the
// lease is another's, or the import cancelled.
func (j *importJob) hold(ctx context.Context, stop context.CancelCauseFunc) {
	t := time.NewTicker(importLease / 20)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		held, err := j.q.ImportRenew(ctx, db.ImportRenewParams{ID: j.c.ID, Lease: j.c.Lease, Until: j.s.now().Add(importLease)})
		if err == nil && !held {
			stop(errImportLost)
			return
		}
	}
}

func held(ok bool, err error) error {
	if err == nil && !ok {
		return errImportLost
	}
	return err
}

func (j *importJob) work(ctx context.Context) error {
	// One left by a worker that was killed, or whose import was cancelled.
	if j.c.Credential != "" {
		if err := j.dropCredential(ctx, j.c.Credential); err != nil {
			return err
		}
	}
	switch j.c.State {
	case "planning":
		return j.plan(ctx)
	case "importing":
		if !j.c.Granted {
			return importFatal("The org may no longer use the connection.")
		}
	default:
		return nil
	}
	if j.c.Phase == "repo" {
		if err := j.makeRepo(ctx); err != nil {
			return err
		}
	}
	if j.c.Phase == "git" {
		if err := j.fetch(ctx); err != nil {
			return err
		}
	}
	if j.c.Phase != "lfs" && j.c.Phase != "scan" {
		if err := j.metadata(ctx); err != nil {
			return err
		}
	}
	if j.c.Phase == "lfs" {
		if err := j.files(ctx); err != nil {
			return err
		}
	}
	return j.scan(ctx)
}

// phase moves the row on, and j with it.
func (j *importJob) phase(ctx context.Context, to string, gen int64, branch string, report api.ImportReport) error {
	b, err := json.Marshal(report)
	if err != nil {
		return err
	}
	if err := held(j.q.ImportPhase(ctx, db.ImportPhaseParams{ID: j.c.ID, Lease: j.c.Lease, Phase: to, Generation: gen, Branch: branch, Report: b, Now: j.s.now()})); err != nil {
		return err
	}
	j.c.Phase, j.c.Attempts = to, 1
	return nil
}

// --- the source ---

// source signs in to the source, for one repo and no more than perms where
// the connection can be narrowed, and reads the repo.
func (j *importJob) source(ctx context.Context, perms map[string]string) (*github.Client, github.Repo, string, error) {
	return j.sourceFor(ctx, perms, false)
}

// sourceFor is source, and with wide, for every repo the App may read
// rather than this one: an issue of another repo can then be named.
func (j *importJob) sourceFor(ctx context.Context, perms map[string]string, wide bool) (*github.Client, github.Repo, string, error) {
	owner, name, _ := strings.Cut(j.c.Source, "/")
	c, err := j.s.openSource(ctx, j.c.ConnectionID, j.c.Host, j.c.Auth, j.c.AppID, j.c.Secret)
	if err != nil {
		return nil, github.Repo{}, "", err
	}
	if j.c.Auth != "app" {
		r, err := c.Repo(ctx, owner, name)
		if github.Status(err) == http.StatusNotFound {
			err = importFatal("The connection can't read " + j.c.Source + ", or there is no such repository.")
		}
		tok := ""
		if err == nil {
			tok, err = c.Auth(ctx)
		}
		return c, r, tok, err
	}
	in, err := c.RepoInstallation(ctx, owner, name)
	if github.Status(err) == http.StatusNotFound {
		err = importFatal("The App isn't installed for " + j.c.Source + ", or there is no such repository.")
	}
	if err != nil {
		return nil, github.Repo{}, "", err
	}
	// The repo's id comes first, to narrow the token to it.
	look, _, err := c.InstallationToken(ctx, in, nil, map[string]string{"metadata": "read"})
	if err != nil {
		return nil, github.Repo{}, "", err
	}
	as := *c
	as.Auth = github.Token(look)
	r, err := as.Repo(ctx, owner, name)
	if err != nil {
		return nil, github.Repo{}, "", err
	}
	repos := []int64{r.ID}
	if wide {
		repos = nil
	}
	tok, until, err := c.InstallationToken(ctx, in, repos, perms)
	if err != nil {
		return nil, github.Repo{}, "", err
	}
	first := tok
	// It lasts an hour, and a large repo's issues take longer.
	as.Auth = func(ctx context.Context) (string, error) {
		if j.s.now().Add(5 * time.Minute).Before(until) {
			return tok, nil
		}
		t, u, err := c.InstallationToken(ctx, in, repos, perms)
		if err == nil {
			tok, until = t, u
		}
		return tok, err
	}
	return &as, r, first, nil
}

// --- plan ---

func (j *importJob) plan(ctx context.Context) error {
	if !j.c.Granted {
		return importFatal("The org may no longer use the connection.")
	}
	if j.c.Kind == "gitlab" {
		return j.planGitlab(ctx)
	}
	if giteaKind(j.c.Kind) {
		return j.planGitea(ctx)
	}
	c, r, _, err := j.source(ctx, map[string]string{"contents": "read", "issues": "read", "metadata": "read", "pull_requests": "read"})
	if err != nil {
		return err
	}
	if !strings.EqualFold(r.FullName, j.c.Source) {
		return importFatal("It is called " + r.FullName + " now. Use that name.")
	}
	owner, name, _ := strings.Cut(r.FullName, "/")
	notes := []api.ImportNote{}
	note := func(level api.ImportNoteLevel, code, msg string) {
		notes = append(notes, api.ImportNote{Level: level, Code: code, Message: msg})
	}
	taken, err := j.q.ImportNameTaken(ctx, db.ImportNameTakenParams{OrgID: j.c.OrgID, Name: j.c.Name})
	if err != nil {
		return err
	}
	if taken {
		note(api.ImportNoteError, "name_taken", "The org has a repository named "+j.c.Name+" already. Give this one another name.")
	}
	if j.s.imports.Handoff == nil {
		note(api.ImportNoteError, "no_handoff", "This server can't lend gitdb a credential yet: its operator sets HAGANE_IMPORT_SECRETS.")
	}
	if r.SizeKiB > importMaxKiB {
		note(api.ImportNoteError, "too_large", fmt.Sprintf("It is about %d GiB, and at most %d can be brought.", r.SizeKiB>>20, importMaxKiB>>20))
	}
	if r.Private && j.c.Visibility != "private" {
		note(api.ImportNoteWarning, "wider", "It isn't public there, and will be "+j.c.Visibility+" here.")
	}
	attrs, err := c.File(ctx, owner, name, ".gitattributes")
	if err != nil {
		return err
	}
	lfs := strings.Contains(attrs, "filter=lfs")
	switch {
	case lfs && j.s.blobs == nil:
		note(api.ImportNoteWarning, "lfs_off", "It keeps files in Git LFS. They won't come over, as this server has nowhere to keep them: the repository will have pointers in their place.")
	case lfs:
		note(api.ImportNoteInfo, "lfs", "It keeps files in Git LFS. They come over last, old versions too.")
	}
	flows, err := c.Files(ctx, owner, name, ".github/workflows")
	if err != nil {
		return err
	}
	if len(flows) > 0 {
		note(api.ImportNoteWarning, "workflows", "Its workflows run here from the first push after the import is finished: "+strings.Join(flows[:min(len(flows), 20)], ", ")+".")
	}
	n, err := c.Counts(ctx, owner, name)
	if err != nil {
		return err
	}
	many := func(n int, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	issues := many(n.Issues, "issue")
	if !r.HasIssues {
		issues = "no issues, which are turned off there"
	}
	note(api.ImportNoteInfo, "brings", "Branches, tags, labels and milestones come over, with "+many(n.Pulls, "pull request")+" and "+issues+".")
	note(api.ImportNoteInfo, "planning", "Sub-issues, what blocks what, issue types and fields come over too, and the projects its issues are in.")
	note(api.ImportNoteInfo, "leaves", "Releases don't, in this version.")
	if n.Pulls > 0 {
		note(api.ImportNoteInfo, "reviews", "Approvals from there are shown, and count toward no merge here.")
	}
	if r.HasWiki {
		note(api.ImportNoteInfo, "wiki", "If it has a wiki, that doesn't come over.")
	}
	if r.Archived {
		note(api.ImportNoteInfo, "archived", "It is archived there, and will be here.")
	}
	if ac, owner, name, err := j.advisorySource(ctx); err != nil {
		return err
	} else {
		var as []importer.Issue
		readable := false
		if ac != nil {
			if as, readable, err = ac.Advisories(ctx, owner, name); err != nil {
				return err
			}
		}
		level, msg := advisoryNote(as, readable)
		note(level, "advisories", msg)
	}
	b, err := json.Marshal(notes)
	if err != nil {
		return err
	}
	return held(j.q.ImportPlanned(ctx, db.ImportPlannedParams{ID: j.c.ID, Lease: j.c.Lease, Description: cut(r.Description, 2048),
		DefaultBranch: defaultOf(r), Topics: importTopics(r.Topics), Archived: r.Archived, HasLfs: lfs, Plan: b, Now: j.s.now()}))
}

// defaultOf is the source's default branch, if it may be one here.
func defaultOf(r github.Repo) string {
	if !validBranch(r.DefaultBranch) {
		return importNoBranch
	}
	return r.DefaultBranch
}

// cut shortens s to n characters.
func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// importTopic is what 00039 takes.
var importTopic = regexp.MustCompile(`^[a-z0-9][-.a-z0-9]{0,34}$`)

// importTopics keeps the topics that would be valid here.
func importTopics(ts []string) []string {
	out := []string{}
	for _, t := range ts {
		if len(out) < 25 && importTopic.MatchString(t) {
			out = append(out, t)
		}
	}
	return out
}

// --- the repo, its history, and its scan ---

func (j *importJob) makeRepo(ctx context.Context) error {
	id, err := j.q.ImportMakeRepo(ctx, db.ImportMakeRepoParams{ID: j.c.ID, Lease: j.c.Lease, Now: j.s.now()})
	if store.IsUniqueViolation(err, "repos_live_name") {
		return importFatal("The org has a repository named " + j.c.Name + " already.")
	}
	if err := held(id != uuid.Nil, err); err != nil {
		return err
	}
	if j.c.GitdbID == 0 {
		gid, err := j.git.ImportCreate(ctx, id.String(), j.c.GitdbOrg)
		if err != nil {
			return err
		}
		if err := held(j.q.ImportMade(ctx, db.ImportMadeParams{ID: j.c.ID, Lease: j.c.Lease, GitdbID: gid})); err != nil {
			return err
		}
		j.c.GitdbID = gid
	}
	j.c.RepoID = id
	if err := j.git.ImportName(ctx, j.c.GitdbID, GitdbName(j.c.Name)); err != nil {
		return err
	}
	return j.phase(ctx, "git", 0, "", api.ImportReport{})
}

// fetch brings the branches, the tags and the heads of pull requests. The source's are listed before and
// after: one that is in both lists and not here was lost, where one that
// is in either alone came or went meanwhile.
func (j *importJob) fetch(ctx context.Context) error {
	if j.c.Kind == "gitlab" {
		return j.fetchGitlab(ctx)
	}
	if giteaKind(j.c.Kind) {
		return j.fetchGitea(ctx)
	}
	c, r, tok, err := j.source(ctx, map[string]string{"contents": "read"})
	if err != nil {
		return err
	}
	// The token above goes to gitdb, so it may read contents alone: the
	// highest number takes another.
	last, err := j.lastNumber(ctx)
	if err != nil {
		return err
	}
	owner, name, _ := strings.Cut(r.FullName, "/")
	names := func(kind string) ([]string, error) {
		out, all, err := c.RefNames(ctx, owner, name, kind, importRefs)
		if err == nil && !all {
			err = importFatal(fmt.Sprintf("It has more than %d %s, which is more than can be brought.", importRefs, kind))
		}
		return out, err
	}
	key, branch := RepoKey{ID: j.c.RepoID.String(), GitdbID: j.c.GitdbID}, defaultOf(r)
	// Pull requests' heads keep GitHub's names, which are ours. Not
	// refs/pull/N/merge, which is GitHub's own trial of merging.
	report, err := j.fetchRefs(ctx, key, branch, j.c.Host+"/"+r.FullName+".git", "x-access-token", tok, names, importPullSpecs(last, importRefs*3/4)...)
	if err != nil {
		return err
	}
	return j.finishFetch(ctx, key, branch, report)
}

// fetchRefs fetches a source's branches and tags from url, as user with
// tok, and then each of more, and says what came. names lists the
// source's branches or tags.
func (j *importJob) fetchRefs(ctx context.Context, key RepoKey, branch, url, user, tok string, names func(kind string) ([]string, error), more ...[]string) (api.ImportReport, error) {
	kinds := []string{"branches", "tags"}
	before := map[string][]string{}
	report := api.ImportReport{}
	for _, k := range kinds {
		var err error
		if before[k], err = names(k); err != nil {
			return report, err
		}
	}
	if len(before["branches"])+len(before["tags"]) > 0 { // an empty repo has nothing to fetch
		err := j.withCredential(ctx, tok, func(ref string) error {
			fetch := func(prune bool, specs ...string) error {
				_, err := j.git.ImportFetch(ctx, j.c.GitdbID, importer.Fetch{URL: url,
					Username: user, SecretRef: ref, Refspecs: specs, Prune: prune, Timeout: importTimeout})
				return err
			}
			// A default branch renamed since the last fetch: HEAD goes to
			// the new one first, as gitdb won't delete the one it is at.
			if _, had, err := j.s.git.Branch(ctx, key, j.c.DefaultBranch); err != nil {
				return err
			} else if had && branch != j.c.DefaultBranch && slices.Contains(before["branches"], branch) {
				if err := fetch(false, "+refs/heads/"+branch+":refs/heads/"+branch); err != nil {
					return err
				}
				if err := j.s.git.SetHead(ctx, key, branch); err != nil {
					return err
				}
			}
			// Tags apart, so that neither need count for the other's limit.
			if err := fetch(true, "+refs/heads/*:refs/heads/*"); err != nil {
				return err
			}
			if err := fetch(true, "+refs/tags/*:refs/tags/*"); err != nil {
				return err
			}
			for _, specs := range more {
				if err := fetch(true, specs...); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return report, err
		}
	}
	for _, k := range kinds {
		after, err := names(k)
		if err != nil {
			return report, err
		}
		here, err := j.refNames(ctx, k)
		if err != nil {
			return report, err
		}
		still := map[string]bool{}
		for _, n := range before[k] {
			still[n] = true
		}
		n := api.ImportRefCount{Source: len(after), Arrived: len(here), Missing: []string{}}
		lost := 0
		for _, x := range after {
			if still[x] && !here[x] {
				if lost++; len(n.Missing) < 20 {
					n.Missing = append(n.Missing, x)
				}
			}
		}
		if lost > 0 {
			return report, importFatal(fmt.Sprintf("%d of its %s didn't arrive: %s.", lost, k, strings.Join(n.Missing, ", ")))
		}
		if k == "tags" {
			report.Tags = &n
		} else {
			report.Branches = &n
		}
	}
	return report, nil
}

// finishFetch puts HEAD at branch, and moves the repo on to its labels.
func (j *importJob) finishFetch(ctx context.Context, key RepoKey, branch string, report api.ImportReport) error {
	// HEAD can only be at a branch that is there. An empty repo's stays
	// where gitdb put it, and that is then its default branch here too.
	if _, ok, err := j.s.git.Branch(ctx, key, branch); err != nil {
		return err
	} else if !ok {
		branch = importNoBranch
	} else if err := j.s.git.SetHead(ctx, key, branch); err != nil {
		return err
	}
	// Moving HEAD is a change of its own, so this is read last.
	gen, err := j.s.git.Generation(ctx, key)
	if err != nil {
		return err
	}
	return j.phase(ctx, "labels", gen, branch, report)
}

// lastNumber is the highest an issue or pull request has at the source.
func (j *importJob) lastNumber(ctx context.Context) (int64, error) {
	c, r, _, err := j.source(ctx, map[string]string{"issues": "read", "metadata": "read", "pull_requests": "read"})
	if err != nil {
		return 0, err
	}
	owner, name, _ := strings.Cut(r.FullName, "/")
	n, err := c.Counts(ctx, owner, name)
	return n.Last, err
}

// refNames is the branches or tags the repo has here.
func (j *importJob) refNames(ctx context.Context, kind string) (map[string]bool, error) {
	k, out := RepoKey{ID: j.c.RepoID.String(), GitdbID: j.c.GitdbID}, map[string]bool{}
	for token := ""; ; {
		var err error
		if kind == "tags" {
			var ts []Tag
			ts, token, err = j.s.git.ListTags(ctx, k, "name", token, 100)
			for _, t := range ts {
				out[t.Name] = true
			}
		} else {
			var bs []Ref
			bs, token, err = j.s.git.ListBranches(ctx, k, token, 100)
			for _, b := range bs {
				out[b.Name] = true
			}
		}
		if err != nil || token == "" {
			return out, err
		}
	}
}

// withCredential lends gitdb the token while f runs. Its name is on the
// row before it is written, so that whoever has the row next can remove it
// if this worker is killed.
func (j *importJob) withCredential(ctx context.Context, token string, f func(ref string) error) (err error) {
	if j.s.imports.Handoff == nil {
		return importFatal("This server can't lend gitdb a credential: its operator sets HAGANE_IMPORT_SECRETS.")
	}
	name := "hagane-import-" + j.c.Lease.String()
	if err := held(j.q.ImportCredential(ctx, db.ImportCredentialParams{ID: j.c.ID, Lease: j.c.Lease, Name: name})); err != nil {
		return err
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		// Not the import's failure: the row still names it, and is due.
		if err := j.dropCredential(dctx, name); err != nil {
			slog.Error("import: a credential is still in the secret store", "name", name, "err", err)
		}
	}()
	ref, err := j.s.imports.Handoff.Put(ctx, name, token)
	if err != nil {
		return fmt.Errorf("lending gitdb the credential: %w", err)
	}
	return f(ref)
}

func (j *importJob) dropCredential(ctx context.Context, name string) error {
	if j.s.imports.Handoff == nil {
		return errors.New("no secret store to remove a credential from (HAGANE_IMPORT_SECRETS)")
	}
	if err := j.s.imports.Handoff.Delete(ctx, name); err != nil {
		return err
	}
	_, err := j.q.ImportCredential(ctx, db.ImportCredentialParams{ID: j.c.ID, Lease: j.c.Lease, Was: name})
	return err
}

// scan waits for gitdb to have looked for secrets in what was fetched.
func (j *importJob) scan(ctx context.Context) error {
	sc, err := j.git.ImportScan(ctx, j.c.GitdbID)
	if err != nil {
		return err
	}
	if !sc.Done {
		why := ""
		if sc.Error != "" {
			why = "The secret scan failed, and is being tried again: " + sc.Error
		}
		return importLater{at: j.s.now().Add(importScanWait), why: why}
	}
	if sc.LiveTokens > 0 {
		return importFatal(fmt.Sprintf("%d of gitdb's own tokens in its history still work. Revoke them, then start again.", sc.LiveTokens))
	}
	report := api.ImportReport{Secrets: &sc.Findings}
	for _, r := range sc.Rules {
		report.SecretRules = append(report.SecretRules, api.ImportFinding{Rule: r.Rule, Category: r.Category, Findings: r.Findings})
	}
	b, err := json.Marshal(report)
	if err != nil {
		return err
	}
	return held(j.q.ImportArrived(ctx, db.ImportArrivedParams{ID: j.c.ID, Lease: j.c.Lease, Report: b, Now: j.s.now()}))
}

// checkConnection tries a connection that hasn't been for a day.
func (s *Server) checkConnection(ctx context.Context) (bool, error) {
	qs := s.store.Queries()
	due, err := qs.ImportConnectionDue(ctx, s.now())
	if err != nil || len(due) == 0 {
		return false, err
	}
	d := due[0]
	var who sourceAccount
	if d.Kind == "gitlab" {
		var c *gitlab.Client
		if c, _, err = s.openGitlab(ctx, d.ID, d.Host, d.Auth, d.Secret, 0); err == nil {
			who, err = tryGitlab(ctx, c)
		}
	} else if giteaKind(d.Kind) {
		var c *gitea.Client
		if c, err = s.openGitea(ctx, d.ID, d.Kind, d.Host, d.Secret); err == nil {
			who, err = tryGitea(ctx, c)
		}
	} else {
		var c *github.Client
		if c, err = s.openSource(ctx, d.ID, d.Host, d.Auth, d.AppID, d.Secret); err == nil {
			who, err = trySource(ctx, c, d.Auth, d.AppID)
		}
	}
	msg := ""
	if err != nil {
		msg = sourceError(err)
	}
	return true, qs.ImportConnectionChecked(ctx, db.ImportConnectionCheckedParams{ID: d.ID, Account: who.account, ExpiresAt: who.expires, Err: msg, Now: s.now()})
}
