package server

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha1" // #nosec G505 -- fake commit ids, SHA-1 as git's are
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing/iotest"
	"time"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/signing"
)

// FakeGit stands in for gitdb until its Go client lands: a tiny linear history per repo,
// enough to drive every code page through the generated handlers and the
// conformance checker. It answers what the gitdb RPCs in Git's comment
// would, not how they compute it.
type FakeGit struct {
	// ArchiveBreaks makes SourceArchive's stream fail partway.
	ArchiveBreaks bool
	mu            sync.Mutex
	repos         map[string]*fakeRepo
	nextID        int64
	// The ref log StreamRefUpdates serves, and gitdb principal ids by
	// gitdb user, for the events of writes made for one.
	log     []RefEvent
	UserIDs map[string]int64
	// Links are LinkIdentity's, issuer and subject to the user's name
	// ("issuer subject": name).
	Links map[string]string
	// UsersDown makes ProvisionUser and LinkIdentity fail as an
	// unreachable gitdb would.
	UsersDown bool
	// Clock stamps the ref log's events; time.Now when nil. A test on the
	// server's clock (Advance) sets it so pushes sort among its writes.
	Clock func() time.Time
	// epoch tags the cursors this FakeGit gives, so that one a database
	// kept from another process's is lost, not resumed in a different
	// log. seeded is where an empty cursor starts: the log's end, except
	// that SeedWorkflows's pushes, made before anything streams, are kept.
	epoch  string
	seeded int
	// access is the git access log StreamGitAccess serves (AddGitAccess).
	access []GitAccessRecord
	// remotes and mirrorCalls are the mirror fakes' (SetRemote).
	remotes     map[string]string
	mirrorCalls []string
	// Orgs are those CreateOrg made.
	Orgs []string
	// Sizes are what RepoSizes says each repo takes, by gitdb id.
	Sizes map[int64]int64
	// Forge are gitdb's signing keys, for ForgeKeys.
	Forge []signing.ForgeKey
	// SSHKeys are the keys AddSSHKey registered and RevokeSSHKey hasn't
	// revoked, by gitdb id.
	SSHKeys map[int64]FakeSSHKey
	SSHCAs  map[int64]FakeSSHCA
	// Protection and Findings are repos' secret scanning, by gitdb id.
	Protection map[int64]string
	Findings   map[int64][]SecretFinding
	Approvals  int
	// Renames records RenameRepo calls ("org/from -> org/to"), for tests.
	Renames []string
	// Transfers records transfer calls ("offer <id> -> to", "accept <id> ->
	// to", "cancel <id>", by Hagane's repo id), for tests.
	Transfers []string
	// FailMerge, when set, is asked before each Merge: its error is the
	// merge's, for tests of gitdb failing partway through a request.
	FailMerge func(Merge) error
	// Files are the Git LFS files ImportFiles lists, by the repo's name.
	Files map[string][]importer.File
	// Remotes are the servers ImportFetch reaches: by URL, each full ref's
	// README. Fetch, when set, is called first, and its error is the
	// fetch's.
	Remotes map[string]map[string]string
	Fetch   func(context.Context, importer.Fetch) error
	// Scan is what ImportScan answers; done and clean when nil.
	Scan func() importer.Scan
}

type fakeRepo struct {
	gid      int64  // gitdb's id
	path     string // org/name in gitdb
	gen      int64
	head     string
	commits  map[string]*fakeCommit
	branches map[string]string
	tags     map[string]string // lightweight, so name -> commit
	refs     map[string]string // full refs other than branches and tags (refs/pull/N/head)
	offered  string            // the org it is offered to, while it is
	forkOf   string            // the source's Hagane id
}

// borrow copies into r the commits src has from id down, as gitdb copies a
// fork network's objects with a write.
func (r *fakeRepo) borrow(src *fakeRepo, id string) {
	if id == "" || r.commits[id] != nil {
		return
	}
	c := src.commits[id]
	if c == nil {
		return
	}
	r.commits[id] = c
	r.borrow(src, c.parent)
	r.borrow(src, c.parent2)
}

// network says a and b are in one fork network.
func (g *FakeGit) network(a, b string) bool {
	root := func(id string) string {
		for g.repos[id] != nil && g.repos[id].forkOf != "" {
			id = g.repos[id].forkOf
		}
		return id
	}
	return root(a) == root(b)
}

type fakeCommit struct {
	id, parent, message string
	parent2             string // a merge's source
	when                time.Time
	files               map[string]string // the whole tree: path -> content
	sig                 *SignedPayload    // SignCommit's
	committer           string            // the committer's email; the fixture's when empty
}

// fakeChange is one step of a fixture history.
type fakeChange struct {
	branch, from, message string
	set                   map[string]string
	del                   []string
}

// NewFakeGit returns a fake gitdb with the same small history in each repo,
// plus the extra branches given (each at main's tip).
func NewFakeGit(now time.Time, branches map[string][]string, repos ...string) *FakeGit {
	g := newFakeGit(now, repos...)
	for id, names := range branches {
		r := g.repos[id]
		for _, n := range names {
			if _, ok := r.branches[n]; !ok {
				r.branches[n] = r.branches["main"]
			}
		}
	}
	return g
}

func (g *FakeGit) clock() time.Time {
	if g.Clock != nil {
		return g.Clock()
	}
	return time.Now()
}

func newFakeGit(now time.Time, repos ...string) *FakeGit {
	g := &FakeGit{repos: map[string]*fakeRepo{}, epoch: strconv.FormatInt(time.Now().UnixNano(), 36), seeded: -1}
	for _, id := range repos {
		r := &fakeRepo{gen: 7, head: "main", commits: map[string]*fakeCommit{}, branches: map[string]string{}, tags: map[string]string{}}
		for i, ch := range []fakeChange{
			{branch: "main", message: "First commit", set: map[string]string{
				"README.md": "# widgets\n\nMakes widgets.\n", "cmd/widgets/main.go": "package main\n\nfunc main() {}\n", "logo.png": "\x89PNG\x00\x01"}},
			{branch: "main", message: "Print a widget\n\nSigned-off-by: Alice <alice@acme.test>", set: map[string]string{
				"cmd/widgets/main.go": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"widget\") }\n", "docs/guide.md": "# Guide\n"}},
			{branch: "feature/x", from: "main", message: "Add the w package", set: map[string]string{"pkg/w/w.go": "package w\n"}},
			{branch: "feature/x", message: "Drop the guide", del: []string{"docs/guide.md"}},
		} {
			r.commit(ch, now.Add(time.Duration(i)*time.Hour))
		}
		for c := r.commits[r.branches["main"]]; c != nil; c = r.commits[c.parent] {
			if c.parent == "" {
				r.tags["v0.1.0"] = c.id
			}
		}
		g.repos[id] = r
	}
	return g
}

func (r *fakeRepo) commit(ch fakeChange, when time.Time) {
	parent := r.branches[ch.branch]
	if parent == "" && ch.from != "" {
		parent = r.branches[ch.from]
	}
	files := map[string]string{}
	if p := r.commits[parent]; p != nil {
		for k, v := range p.files {
			files[k] = v
		}
	}
	for k, v := range ch.set {
		files[k] = v
	}
	for _, k := range ch.del {
		delete(files, k)
	}
	sum := sha1.Sum(fmt.Appendf(nil, "%s\x00%s\x00%v", parent, ch.message, files)) // #nosec G401 -- a fake commit id, SHA-1 as git's are
	c := &fakeCommit{id: hex.EncodeToString(sum[:]), parent: parent, message: ch.message, when: when, files: files}
	r.commits[c.id] = c
	r.branches[ch.branch] = c.id
}

// Push moves a branch to a new commit setting files, as a push would, and
// bumps the generation.
func (g *FakeGit) Push(repo, branch, message string, set map[string]string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.push(repo, branch, message, set, 0)
}

// PushAs is Push by the gitdb principal who.
func (g *FakeGit) PushAs(repo, branch, message string, set map[string]string, who int64) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.push(repo, branch, message, set, who)
}

func (g *FakeGit) push(repo, branch, message string, set map[string]string, who int64) string {
	r := g.repos[repo]
	old := r.branches[branch]
	r.commit(fakeChange{branch: branch, message: message, set: set}, time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC))
	r.gen++
	g.record(repo, r, "git", who, RefUpdate{Name: "refs/heads/" + branch, Old: old, New: r.branches[branch]})
	return r.branches[branch]
}

// PushDelete is Push deleting files.
func (g *FakeGit) PushDelete(repo, branch, message string, del ...string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := g.repos[repo]
	old := r.branches[branch]
	r.commit(fakeChange{branch: branch, message: message, del: del}, time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC))
	r.gen++
	g.record(repo, r, "git", 0, RefUpdate{Name: "refs/heads/" + branch, Old: old, New: r.branches[branch]})
	return r.branches[branch]
}

// MoveAs points a branch at a commit it has, as a push by who would.
func (g *FakeGit) MoveAs(repo, branch, to string, who int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := g.repos[repo]
	old := r.branches[branch]
	r.branches[branch] = to
	r.gen++
	g.record(repo, r, "git", who, RefUpdate{Name: "refs/heads/" + branch, Old: old, New: to})
}

// TagAs points a tag at a commit it has, or with to "" deletes it, as a
// push by who would.
func (g *FakeGit) TagAs(repo, tag, to string, who int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := g.repos[repo]
	old := r.tags[tag]
	if to == "" {
		delete(r.tags, tag)
	} else {
		r.tags[tag] = to
	}
	r.gen++
	g.record(repo, r, "git", who, RefUpdate{Name: "refs/tags/" + tag, Old: old, New: to})
}

// record logs a ref transaction.
func (g *FakeGit) record(id string, r *fakeRepo, via string, who int64, us ...RefUpdate) {
	g.log = append(g.log, RefEvent{Repo: RepoKey{ID: id}, Generation: r.gen, Updates: us, Principal: who, Via: via, At: g.clock()})
}

// actor is the gitdb id a write is made for, as gitdb records it.
func (g *FakeGit) actor(ctx context.Context) int64 { return g.UserIDs[GitdbUser(ctx)] }

func (g *FakeGit) StreamRefUpdates(ctx context.Context, cursor string, fn func([]RefEvent, string) error) error {
	g.mu.Lock()
	n := 0
	plain, tagged := cursor, false
	if e, v, ok := strings.Cut(cursor, "."); ok {
		plain, tagged = v, e == g.epoch
	}
	if cursor == "" {
		n = len(g.log) // from now on
		if g.seeded >= 0 {
			n = g.seeded
		}
		g.seeded = -1
	} else if v, err := strconv.Atoi(plain); err == nil && v <= len(g.log) && (tagged || !strings.Contains(cursor, ".")) {
		n = v
	} else {
		g.mu.Unlock()
		return ErrCursorLost
	}
	evs := slices.Clone(g.log[n:])
	end := len(g.log)
	g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(evs, g.epoch+"."+strconv.Itoa(end))
}

// AddGitAccess appends records to the git access log, as gitdb's router
// would on clones, fetches and refusals. A record's ID is set if zero.
func (g *FakeGit) AddGitAccess(recs ...GitAccessRecord) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, r := range recs {
		if r.ID == 0 {
			r.ID = int64(len(g.access) + 1)
		}
		if r.At.IsZero() {
			r.At = g.clock()
		}
		g.access = append(g.access, r)
	}
}

// StreamGitAccess serves the git access log from cursor, as StreamRefUpdates
// serves the ref log: an empty cursor starts at the log's end, and a cursor
// from another FakeGit is lost.
func (g *FakeGit) StreamGitAccess(ctx context.Context, cursor string, fn func([]GitAccessRecord, string) error) error {
	g.mu.Lock()
	n := len(g.access)
	if cursor != "" {
		e, v, ok := strings.Cut(cursor, ".")
		i, err := strconv.Atoi(v)
		if !ok || e != g.epoch || err != nil || i > len(g.access) {
			g.mu.Unlock()
			return ErrCursorLost
		}
		n = i
	}
	recs := slices.Clone(g.access[n:])
	end := len(g.access)
	g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(recs, g.epoch+"."+strconv.Itoa(end))
}

// Tip is a branch's commit, for tests.
func (g *FakeGit) Tip(repo, name string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.repos[repo].branches[name]
}

// CreateRepo makes an empty repo, or with AutoInit one commit on its
// default branch. Its gitdb id is a counter.
// CreateOrg records the org, for tests.
func (g *FakeGit) CreateOrg(_ context.Context, name string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !slices.Contains(g.Orgs, name) {
		g.Orgs = append(g.Orgs, name)
	}
	return nil
}

func (g *FakeGit) CreateRepo(_ context.Context, nr NewRepo) (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.repos[nr.ID] != nil {
		return 0, problem(http.StatusConflict, "exists", "The repository exists in gitdb.")
	}
	r := &fakeRepo{path: nr.Org + "/" + nr.Name, gen: 1, head: nr.DefaultBranch, commits: map[string]*fakeCommit{}, branches: map[string]string{}, tags: map[string]string{}}
	if nr.AutoInit {
		r.commit(fakeChange{branch: nr.DefaultBranch, message: "Initial commit", set: map[string]string{"README.md": "# " + nr.Name + "\n"}},
			nr.Author.Date)
		r.gen++
	}
	g.repos[nr.ID] = r
	g.nextID++
	r.gid = g.nextID
	return g.nextID, nil
}

// Fork copies src's commits and refs into a new repo, as a fork network's
// shared pool would let it see them.
func (g *FakeGit) Fork(_ context.Context, src RepoKey, id, org, name string) (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(src.ID)
	if err != nil {
		return 0, err
	}
	if g.repos[id] != nil {
		return 0, problem(http.StatusConflict, "exists", "The repository exists in gitdb.")
	}
	g.repos[id] = &fakeRepo{path: org + "/" + name, gen: 1, head: r.head, commits: maps.Clone(r.commits),
		branches: maps.Clone(r.branches), tags: maps.Clone(r.tags), forkOf: src.ID}
	g.nextID++
	return g.nextID, nil
}

// RenameRepo is metadata in gitdb; the fake keys repos by Hagane id, so it
// only records the call.
func (g *FakeGit) RenameRepo(_ context.Context, key RepoKey, to string, _ time.Duration) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return err
	}
	if r.offered != "" {
		return errInTransfer
	}
	org, _, _ := strings.Cut(r.path, "/")
	g.Renames = append(g.Renames, r.path+" -> "+org+"/"+to)
	r.path = org + "/" + to
	return nil
}

func (g *FakeGit) SetHead(_ context.Context, key RepoKey, branch string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return err
	}
	if r.offered != "" {
		return errInTransfer
	}
	if _, ok := r.branches[branch]; !ok && r.head != branch {
		return problem(http.StatusConflict, "failed_precondition", "refs/heads/"+branch+" doesn't exist")
	}
	if r.head != branch {
		r.head = branch
		r.gen++
	}
	return nil
}

func (g *FakeGit) ListBranches(_ context.Context, key RepoKey, token string, limit int) ([]Ref, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return nil, "", err
	}
	out, next := page(r.branches, token, limit)
	return out, next, nil
}

func (g *FakeGit) Branch(_ context.Context, key RepoKey, name string) (string, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return "", false, err
	}
	c, ok := r.branches[name]
	return c, ok, nil
}

// UpdateRefs applies every update or none, each a compare-and-set, and
// bumps the generation once, as gitdb's ref transaction does.
// ResolveCommit is the commit revision names, if any.
func (g *FakeGit) ResolveCommit(_ context.Context, key RepoKey, revision string) (string, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return "", false, err
	}
	c, err := r.resolve(revision)
	if isNotFound(err) || err == nil && c == nil {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return c.id, true, nil
}

func (g *FakeGit) Ref(_ context.Context, key RepoKey, full string) (string, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return "", false, err
	}
	if n, ok := strings.CutPrefix(full, "refs/tags/"); ok {
		c, ok := r.tags[n]
		if ok {
			return c, true, nil
		}
	}
	if n, ok := strings.CutPrefix(full, "refs/heads/"); ok {
		c, ok := r.branches[n]
		return c, ok, nil
	}
	c, ok := r.refs[full]
	return c, ok, nil
}

func (g *FakeGit) UpdateRefs(ctx context.Context, key RepoKey, updates ...RefUpdate) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return err
	}
	if r.offered != "" {
		return errInTransfer
	}
	for _, u := range updates {
		if u.Source != nil {
			src := g.repos[u.Source.ID]
			if src == nil || !g.network(key.ID, u.Source.ID) {
				return problem(http.StatusBadRequest, "invalid_request", "The source isn't in the fork network.")
			}
			r.borrow(src, u.New)
		}
		if tag, ok := strings.CutPrefix(u.Name, "refs/tags/"); ok && u.Full {
			if r.tags[tag] != u.Old {
				return ErrRefConflict
			}
			continue
		}
		if u.Full {
			if r.refs[u.Name] != u.Old {
				return ErrRefConflict
			}
			continue
		}
		if r.branches[u.Name] != u.Old {
			return ErrRefConflict
		}
		if u.New != "" && !r.has(u.New) {
			return problem(http.StatusBadRequest, "no_such_commit", "No such commit.")
		}
		if u.New == "" && u.Name == r.head {
			return problem(http.StatusConflict, "failed_precondition", "the default branch can't be deleted")
		}
	}
	var logged []RefUpdate
	for _, u := range updates {
		m := r.branches
		if u.Full {
			if r.refs == nil {
				r.refs = map[string]string{}
			}
			m = r.refs
		}
		key := u.Name
		if tag, ok := strings.CutPrefix(u.Name, "refs/tags/"); ok && u.Full {
			if r.tags == nil {
				r.tags = map[string]string{}
			}
			m, key = r.tags, tag
		}
		if u.New == "" {
			delete(m, key)
		} else {
			m[key] = u.New
		}
		name := u.Name
		if !u.Full {
			name = "refs/heads/" + name
		}
		logged = append(logged, RefUpdate{Name: name, Old: u.Old, New: u.New})
	}
	r.gen++
	g.record(key.ID, r, "api", g.actor(ctx), logged...)
	return nil
}

// has says a commit is in the repo (the fake keeps every commit it made).
func (r *fakeRepo) has(id string) bool { return r.commits[id] != nil }

func (g *FakeGit) open(repo string) (*fakeRepo, error) {
	r := g.repos[repo]
	if r == nil {
		return nil, notFound()
	}
	return r, nil
}

// resolve takes what gitdb takes: "", a branch, refs/heads/<branch> or a
// commit id a branch reaches (no expressions).
func (r *fakeRepo) resolve(ref string) (*fakeCommit, error) {
	switch {
	case ref == "":
		ref = r.head
	case strings.HasPrefix(ref, "refs/heads/"):
		ref = strings.TrimPrefix(ref, "refs/heads/")
	case strings.HasPrefix(ref, "refs/tags/"):
		if id, ok := r.tags[strings.TrimPrefix(ref, "refs/tags/")]; ok {
			return r.commits[id], nil
		}
	case strings.HasPrefix(ref, "refs/"):
		if id, ok := r.refs[ref]; ok {
			return r.commits[id], nil
		}
	case commitID.MatchString(ref):
		for _, tip := range slices.Concat(slices.Collect(maps.Values(r.branches)), slices.Collect(maps.Values(r.refs))) {
			for c := r.commits[tip]; c != nil; c = r.commits[c.parent] {
				if c.id == ref {
					return c, nil
				}
			}
		}
		return nil, problem(http.StatusNotFound, "not_found", "No such commit.")
	}
	if id, ok := r.branches[ref]; ok {
		return r.commits[id], nil
	}
	if id, ok := r.tags[ref]; ok {
		return r.commits[id], nil
	}
	return nil, problem(http.StatusNotFound, "not_found", "No such branch, tag or commit.")
}

// under is the subtree's content at path, as one string to compare.
func (c *fakeCommit) under(p string) string {
	if c == nil {
		return ""
	}
	if v, ok := c.files[p]; ok {
		return "f:" + v
	}
	var b strings.Builder
	keys := make([]string, 0, len(c.files))
	for k := range c.files {
		if p == "" || strings.HasPrefix(k, p+"/") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(k + "\x00" + c.files[k] + "\x00")
	}
	return b.String()
}

// lastCommit is the newest commit from c back that changed path.
func (r *fakeRepo) lastCommit(c *fakeCommit, p string) *fakeCommit {
	for ; c != nil; c = r.commits[c.parent] {
		if c.under(p) != r.commits[c.parent].under(p) {
			return c
		}
	}
	return nil
}

func objID(s string) string {
	sum := sha1.Sum([]byte(s)) // #nosec G401 -- a fake object id, SHA-1 as git's are
	return hex.EncodeToString(sum[:])
}

func (r *fakeRepo) toAPI(c *fakeCommit, body bool) api.GitCommit {
	subject, _, _ := strings.Cut(c.message, "\n")
	sig := api.Signature{Name: "Alice", Email: "alice@acme.test", Date: c.when}
	out := api.GitCommit{Id: c.id, TreeId: objID(c.under("")), ParentIds: []string{}, Author: sig, Committer: sig, Subject: subject,
		Signed: c.sig != nil}
	if c.committer != "" {
		out.Committer.Email = c.committer
	}
	if c.parent != "" {
		out.ParentIds = []string{c.parent}
	}
	if c.parent2 != "" {
		out.ParentIds = append(out.ParentIds, c.parent2)
	}
	if body {
		out.Body = c.message
	}
	return out
}

func content(p, data string, limit int) api.FileContent {
	out := api.FileContent{Path: p, Id: objID(data), Size: int64(len(data)), Encoding: "utf-8"}
	if len(data) > limit {
		data, out.Truncated = data[:limit], true
	}
	out.Binary = strings.IndexByte(data, 0) >= 0
	if out.Binary || !utf8.ValidString(data) {
		out.Encoding, out.Content = "base64", base64.StdEncoding.EncodeToString([]byte(data))
	} else {
		out.Content = data
	}
	return out
}

func (g *FakeGit) TreeView(_ context.Context, key RepoKey, ref, dir, token string, limit int, count bool) (api.TreeView, Pin, error) {
	// The fake's page token is an offset; gitdb's is opaque.
	offset := 0
	if token != "" {
		n, err := strconv.Atoi(token)
		if err != nil || n < 0 {
			return api.TreeView{}, Pin{}, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
		offset = n
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return api.TreeView{}, Pin{}, err
	}
	c, err := r.resolve(ref)
	if err != nil {
		return api.TreeView{}, Pin{}, err
	}
	if _, isFile := c.files[dir]; isFile {
		return api.TreeView{}, Pin{}, problem(http.StatusBadRequest, "not_a_directory", "The path is a file; use getBlob.")
	}
	children := map[string]bool{} // name -> is a directory
	for p := range c.files {
		rest, ok := strings.CutPrefix(p, dir+"/")
		if dir == "" {
			rest, ok = p, true
		}
		if !ok {
			continue
		}
		name, _, sub := strings.Cut(rest, "/")
		children[name] = children[name] || sub
	}
	if len(children) == 0 {
		return api.TreeView{}, Pin{}, problem(http.StatusNotFound, "not_found", "No such directory.")
	}
	var entries []api.TreeEntry
	for name, isDir := range children {
		p := path.Join(dir, name)
		e := api.TreeEntry{Name: name, Path: p, Type: "blob", Mode: "100644", Id: objID(c.under(p))}
		if isDir {
			e.Type, e.Mode = "tree", "040000"
		} else {
			e.Size = int64(len(c.files[p]))
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if (entries[i].Type == "tree") != (entries[j].Type == "tree") {
			return entries[i].Type == "tree"
		}
		return entries[i].Name < entries[j].Name
	})
	view := api.TreeView{CommitId: c.id, Commit: r.toAPI(c, false), TreeId: objID(c.under(dir)), Path: dir,
		PathCommitId: r.lastCommit(c, dir).id, TotalEntries: len(entries), Commits: []api.GitCommit{}}
	for _, e := range entries {
		if strings.HasPrefix(strings.ToLower(e.Name), "readme") && e.Type == "blob" {
			view.Readme = content(e.Path, c.files[e.Path], 512<<10)
			break
		}
	}
	entries = entries[min(offset, len(entries)):min(offset+limit, len(entries))]
	if offset+len(entries) < view.TotalEntries {
		view.NextCursor = strconv.Itoa(offset + len(entries))
	}
	seen := map[string]bool{}
	for i := range entries {
		lc := r.lastCommit(c, entries[i].Path)
		entries[i].LastCommitId = lc.id
		if !seen[lc.id] {
			seen[lc.id] = true
			view.Commits = append(view.Commits, r.toAPI(lc, false))
		}
	}
	view.Entries = entries
	if count {
		for x := c; x != nil; x = r.commits[x.parent] {
			if x.under(dir) != r.commits[x.parent].under(dir) {
				view.CommitCount++
			}
		}
	}
	return view, Pin{Generation: r.gen}, nil
}

func (g *FakeGit) file(repo, ref, p string) (*fakeRepo, *fakeCommit, string, error) {
	r, err := g.open(repo)
	if err != nil {
		return nil, nil, "", err
	}
	c, err := r.resolve(ref)
	if err != nil {
		return nil, nil, "", err
	}
	data, ok := c.files[p]
	if !ok {
		if c.under(p) != "" {
			return nil, nil, "", problem(http.StatusBadRequest, "not_a_file", "The path is a directory; use getTree.")
		}
		return nil, nil, "", problem(http.StatusNotFound, "not_found", "No such file.")
	}
	return r, c, data, nil
}

var fakeLanguages = map[string]string{".go": "Go", ".md": "Markdown", ".png": ""}

func (g *FakeGit) BlobView(_ context.Context, key RepoKey, ref, p string) (api.BlobView, Pin, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, c, data, err := g.file(key.ID, ref, p)
	if err != nil {
		return api.BlobView{}, Pin{}, err
	}
	view := api.BlobView{CommitId: c.id, File: content(p, data, 1<<20), Mode: "100644", Language: fakeLanguages[path.Ext(p)],
		LastCommit: r.toAPI(r.lastCommit(c, p), false)}
	view.File.LfsPointer = strings.HasPrefix(data, "version https://git-lfs.github.com/spec/v1\n")
	if !view.File.Binary && !view.File.Truncated {
		view.Lines = strings.Count(data, "\n")
		if data != "" && !strings.HasSuffix(data, "\n") {
			view.Lines++
		}
	}
	return view, Pin{Generation: r.gen}, nil
}

func (g *FakeGit) RawBlob(_ context.Context, key RepoKey, ref, p string) (io.Reader, int64, Pin, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, _, data, err := g.file(key.ID, ref, p)
	if err != nil {
		return nil, 0, Pin{}, err
	}
	return strings.NewReader(data), int64(len(data)), Pin{Generation: r.gen}, nil
}

// Archive is the commit's files as a tar archive, in path order.
func (g *FakeGit) Archive(_ context.Context, key RepoKey, revision string) (io.ReadCloser, string, error) {
	return g.archive(key, revision, "")
}

func (g *FakeGit) archive(key RepoKey, revision, prefix string) (io.ReadCloser, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return nil, "", err
	}
	c, err := r.resolve(revision)
	if err != nil {
		return nil, "", err
	}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, p := range slices.Sorted(maps.Keys(c.files)) {
		data := c.files[p]
		if err := tw.WriteHeader(&tar.Header{Name: prefix + p, Mode: 0o644, Size: int64(len(data)), ModTime: c.when,
			Typeflag: tar.TypeReg}); err != nil {
			return nil, "", err
		}
		if _, err := io.WriteString(tw, data); err != nil {
			return nil, "", err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, "", err
	}
	return io.NopCloser(&b), c.id, nil
}

// Languages counts the bytes of files whose extension names a programming
// language: prose (Markdown) is left out, as linguist leaves it out.
func (g *FakeGit) Languages(_ context.Context, key RepoKey, revision string) ([]Language, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return nil, err
	}
	if revision == "" {
		revision = r.head
	}
	c, err := r.resolve(revision)
	if err != nil {
		return nil, err
	}
	by := map[string]int64{}
	var total int64
	for p, data := range c.files {
		if l := fakeLanguages[path.Ext(p)]; l != "" && l != "Markdown" {
			by[l] += int64(len(data))
			total += int64(len(data))
		}
	}
	out := []Language{}
	for _, l := range slices.Sorted(maps.Keys(by)) {
		out = append(out, Language{Name: l, Bytes: by[l], Share: float64(by[l]) / float64(total)})
	}
	slices.SortStableFunc(out, func(a, b Language) int { return cmp.Compare(b.Bytes, a.Bytes) })
	return out, nil
}

// Bundle is a stand-in for a git bundle: the repo's branches and tags, a
// line each, as "# v2 git bundle" lists them. A repo with none is (nil,
// nil), as gitdb's.
func (g *FakeGit) Bundle(_ context.Context, repo string, _ int64) (io.ReadCloser, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r, err := g.open(repo); err == nil {
		var lines []string
		for name, id := range r.branches {
			lines = append(lines, id+" refs/heads/"+name)
		}
		for name, id := range r.tags {
			lines = append(lines, id+" refs/tags/"+name)
		}
		if len(lines) == 0 {
			return nil, nil
		}
		slices.Sort(lines)
		return io.NopCloser(strings.NewReader("# v2 git bundle\n" + strings.Join(lines, "\n") + "\n\n")), nil
	} else {
		return nil, err
	}
}

// SourceArchive is Archive, gzipped or as a zip.
func (g *FakeGit) SourceArchive(_ context.Context, key RepoKey, revision string, format ArchiveFormat, prefix string) (io.ReadCloser, error) {
	rc, _, err := g.archive(key, revision, prefix)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if format == ArchiveZip {
		tr, zw := tar.NewReader(rc), zip.NewWriter(&b)
		for h, err := tr.Next(); err == nil; h, err = tr.Next() {
			w, err := zw.Create(h.Name)
			if err != nil {
				return nil, err
			}
			if _, err := io.Copy(w, tr); err != nil { // #nosec G110 -- tr reads the tar g.archive just made from the fake's own files
				return nil, err
			}
		}
		err = zw.Close()
	} else {
		zw := gzip.NewWriter(&b)
		_, err = io.Copy(zw, rc)
		err = errors.Join(err, zw.Close())
	}
	if g.ArchiveBreaks {
		return io.NopCloser(io.MultiReader(bytes.NewReader(b.Bytes()[:10]), iotest.ErrReader(errors.New("gitdb went away")))), nil
	}
	return io.NopCloser(&b), err
}

// Grep searches the commit's files with Go's regexp, close enough to
// POSIX extended expressions for tests.
func (g *FakeGit) Grep(_ context.Context, key RepoKey, revision string, q GrepQuery) (GrepResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return GrepResult{}, err
	}
	c, err := r.resolve(revision)
	if err != nil {
		return GrepResult{}, err
	}
	expr := q.Pattern
	if q.Fixed {
		expr = regexp.QuoteMeta(expr)
	}
	if q.IgnoreCase {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return GrepResult{}, problem(http.StatusBadRequest, "invalid_request", "Not a regular expression.")
	}
	max := q.Max
	if max <= 0 {
		max = 1000
	}
	paths := slices.Sorted(maps.Keys(c.files))
	var out GrepResult
	for _, p := range paths {
		if len(q.Paths) > 0 && !slices.ContainsFunc(q.Paths, func(u string) bool {
			return p == u || strings.HasPrefix(p, strings.TrimSuffix(u, "/")+"/")
		}) {
			continue
		}
		for i, l := range strings.Split(c.files[p], "\n") {
			if !re.MatchString(l) {
				continue
			}
			if len(out.Matches) == max {
				out.Truncated = true
				return out, nil
			}
			out.Matches = append(out.Matches, GrepLine{Path: p, Line: i + 1, Text: l})
		}
	}
	return out, nil
}

// diff is a against b, in path order, with whole-file patches.
func diff(a, b *fakeCommit) []api.FileDiff {
	paths := map[string]bool{}
	for p := range a.files {
		paths[p] = true
	}
	for p := range b.files {
		paths[p] = true
	}
	var out []api.FileDiff
	for p := range paths {
		old, inA := a.files[p]
		nw, inB := b.files[p]
		if inA && inB && old == nw {
			continue
		}
		f := api.FileDiff{Path: p, Status: "modified"}
		switch {
		case !inA:
			f.Status = "added"
		case !inB:
			f.Status = "deleted"
		}
		oldLines, newLines := lines(old), lines(nw)
		f.Deletions, f.Additions = len(oldLines), len(newLines)
		if strings.IndexByte(old+nw, 0) >= 0 {
			f.Binary, f.Additions, f.Deletions = true, 0, 0
		} else {
			var b bytes.Buffer
			fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", min(1, len(oldLines)), len(oldLines), min(1, len(newLines)), len(newLines))
			for _, l := range oldLines {
				b.WriteString("-" + l + "\n")
			}
			for _, l := range newLines {
				b.WriteString("+" + l + "\n")
			}
			f.Patch = b.String()
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

var emptyCommit = &fakeCommit{files: map[string]string{}}

func (g *FakeGit) CommitView(_ context.Context, key RepoKey, id string) (api.CommitView, Pin, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return api.CommitView{}, Pin{}, err
	}
	c, err := r.resolve(id)
	if err != nil {
		return api.CommitView{}, Pin{}, err
	}
	parent := r.commits[c.parent]
	if parent == nil {
		parent = emptyCommit
	}
	return api.CommitView{Commit: r.toAPI(c, true), Files: diff(parent, c)}, Pin{Generation: r.gen}, nil
}

// ancestors is c and everything before it, newest first.
func (r *fakeRepo) ancestors(c *fakeCommit) []*fakeCommit {
	var out []*fakeCommit
	for ; c != nil; c = r.commits[c.parent] {
		out = append(out, c)
	}
	return out
}

func (r *fakeRepo) compare(base, head string, threeDot bool) (b, h, mb, from *fakeCommit, err error) {
	if b, err = r.resolve(base); err != nil {
		return
	}
	if h, err = r.resolve(head); err != nil {
		return
	}
	mb = r.mergeBase(b, h)
	from = b
	if threeDot {
		if mb == nil {
			err = problem(http.StatusConflict, "unrelated_histories", "base and head share no history.")
			return
		}
		from = mb
	}
	return
}

// reach is every commit c reaches, c included, through both parents.
func (r *fakeRepo) reach(c *fakeCommit) map[string]bool {
	seen := map[string]bool{}
	for todo := []*fakeCommit{c}; len(todo) > 0; {
		x := todo[0]
		todo = todo[1:]
		if x == nil || seen[x.id] {
			continue
		}
		seen[x.id] = true
		todo = append(todo, r.commits[x.parent], r.commits[x.parent2])
	}
	return seen
}

// only is what head reaches and base doesn't, newest first (breadth first).
func (r *fakeRepo) only(head, base *fakeCommit) []*fakeCommit {
	in := r.reach(base)
	var out []*fakeCommit
	seen := map[string]bool{}
	for todo := []*fakeCommit{head}; len(todo) > 0; {
		x := todo[0]
		todo = todo[1:]
		if x == nil || seen[x.id] || in[x.id] {
			continue
		}
		seen[x.id] = true
		out = append(out, x)
		todo = append(todo, r.commits[x.parent], r.commits[x.parent2])
	}
	return out
}

// mergeBase is the newest commit both reach (breadth first from b).
func (r *fakeRepo) mergeBase(a, b *fakeCommit) *fakeCommit {
	in := r.reach(a)
	seen := map[string]bool{}
	for todo := []*fakeCommit{b}; len(todo) > 0; {
		x := todo[0]
		todo = todo[1:]
		if x == nil || seen[x.id] {
			continue
		}
		if in[x.id] {
			return x
		}
		seen[x.id] = true
		todo = append(todo, r.commits[x.parent], r.commits[x.parent2])
	}
	return nil
}

// merge3 merges a and b's trees from base's: a path both changed, and
// differently, conflicts.
func merge3(base, a, b *fakeCommit) (map[string]string, []string) {
	get := func(c *fakeCommit, p string) (string, bool) {
		if c == nil {
			return "", false
		}
		v, ok := c.files[p]
		return v, ok
	}
	paths := map[string]bool{}
	for _, c := range []*fakeCommit{base, a, b} {
		if c != nil {
			for p := range c.files {
				paths[p] = true
			}
		}
	}
	out := map[string]string{}
	var conflicts []string
	for p := range paths {
		o, oo := get(base, p)
		x, xo := get(a, p)
		y, yo := get(b, p)
		var v string
		var ok bool
		switch {
		case x == y && xo == yo:
			v, ok = x, xo
		case x == o && xo == oo:
			v, ok = y, yo
		case y == o && yo == oo:
			v, ok = x, xo
		default:
			conflicts = append(conflicts, p)
			continue
		}
		if ok {
			out[p] = v
		}
	}
	slices.Sort(conflicts)
	return out, conflicts
}

// add makes a commit.
func (r *fakeRepo) add(parent, parent2, message string, files map[string]string, when time.Time) *fakeCommit {
	sum := sha1.Sum(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%v\x00%d", parent, parent2, message, files, when.UnixNano())) // #nosec G401 -- a fake commit id, SHA-1 as git's are
	c := &fakeCommit{id: hex.EncodeToString(sum[:]), parent: parent, parent2: parent2, message: message, when: when, files: files}
	r.commits[c.id] = c
	return c
}

// replay applies each of cs (newest first) onto onto, oldest first: its
// change from its first parent.
func (r *fakeRepo) replay(onto *fakeCommit, cs []*fakeCommit, when time.Time) *fakeCommit {
	tip := onto
	for i := len(cs) - 1; i >= 0; i-- {
		c := cs[i]
		files := maps.Clone(tip.files)
		var prev map[string]string
		if p := r.commits[c.parent]; p != nil {
			prev = p.files
		}
		for k, v := range c.files {
			if prev[k] != v {
				files[k] = v
			}
		}
		for k := range prev {
			if _, ok := c.files[k]; !ok {
				delete(files, k)
			}
		}
		tip = r.add(tip.id, "", c.message, files, when)
	}
	return tip
}

func (g *FakeGit) Merge(ctx context.Context, key RepoKey, m Merge) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.FailMerge != nil {
		if err := g.FailMerge(m); err != nil {
			return "", err
		}
	}
	r, err := g.open(key.ID)
	if err != nil {
		return "", err
	}
	tip, ok := r.branches[m.Target]
	if !ok {
		return "", notFound()
	}
	if tip != m.ExpectedTarget {
		return "", ErrRefConflict
	}
	from := r
	if m.SourceRepo != nil {
		if from = g.repos[m.SourceRepo.ID]; from == nil || !g.network(key.ID, m.SourceRepo.ID) {
			return "", problem(http.StatusBadRequest, "invalid_request", "The source isn't in the fork network.")
		}
	}
	src, err := from.resolve(m.Source)
	if err != nil {
		return "", err
	}
	r.borrow(from, src.id)
	tgt, when := r.commits[tip], m.Author.Date
	mb := r.mergeBase(tgt, src)
	if m.Method == "fast_forward" {
		if !r.reach(src)[tgt.id] {
			return "", &MergeConflict{}
		}
		r.branches[m.Target] = src.id
		r.gen++
		g.record(key.ID, r, "api", g.actor(ctx), RefUpdate{Name: "refs/heads/" + m.Target, Old: tip, New: src.id})
		return src.id, nil
	}
	if m.Upstream != "" {
		// --onto: the target's commits that neither the source nor upstream
		// reach, replayed onto the source.
		if m.Method != "rebase_onto_source" {
			return "", problem(http.StatusBadRequest, "invalid_request", "upstream is only for rebase_onto_source.")
		}
		up, err := r.resolve(m.Upstream)
		if err != nil {
			return "", err
		}
		skip := r.reach(up)
		var cs []*fakeCommit
		for _, c := range r.only(tgt, src) {
			if !skip[c.id] {
				cs = append(cs, c)
			}
		}
		// Each commit picked as git would: its parent to it, onto what's
		// been replayed so far.
		cur := src
		for i := len(cs) - 1; i >= 0; i-- {
			files, conflicts := merge3(r.commits[cs[i].parent], cur, cs[i])
			if len(conflicts) > 0 {
				return "", &MergeConflict{Paths: conflicts}
			}
			cur = &fakeCommit{files: files}
		}
		out := r.replay(src, cs, when)
		r.branches[m.Target] = out.id
		r.gen++
		g.record(key.ID, r, "api", g.actor(ctx), RefUpdate{Name: "refs/heads/" + m.Target, Old: tip, New: out.id})
		return out.id, nil
	}
	files, conflicts := merge3(mb, tgt, src)
	if len(conflicts) > 0 {
		return "", &MergeConflict{Paths: conflicts}
	}
	var out *fakeCommit
	switch m.Method {
	case "merge":
		out = r.add(tgt.id, src.id, m.Message, files, when)
	case "squash":
		out = r.add(tgt.id, "", m.Message, files, when)
	case "rebase":
		out = r.replay(tgt, r.only(src, tgt), when)
	case "rebase_onto_source":
		out = r.replay(src, r.only(tgt, src), when)
	default:
		return "", fmt.Errorf("fake: no merge method %q", m.Method)
	}
	r.branches[m.Target] = out.id
	r.gen++
	g.record(key.ID, r, "api", g.actor(ctx), RefUpdate{Name: "refs/heads/" + m.Target, Old: tip, New: out.id})
	return out.id, nil
}

// ListConflicts: the fake conflicts whole files, so a content conflict's
// merged file is one hunk, ours (target) first.
func (g *FakeGit) ListConflicts(ctx context.Context, key RepoKey, target, source string) ([]Conflict, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return nil, err
	}
	tgt, err := r.resolve(target)
	if err != nil {
		return nil, err
	}
	src, err := r.resolve(source)
	if err != nil {
		return nil, err
	}
	mb := r.mergeBase(tgt, src)
	_, paths := merge3(mb, tgt, src)
	out := make([]Conflict, 0, len(paths))
	for _, p := range paths {
		ours, oo := tgt.files[p]
		theirs, to := src.files[p]
		c := Conflict{Path: p, Type: "content", Message: "CONFLICT (content): Merge conflict in " + p}
		switch {
		case !oo || !to:
			c.Type, c.Message = "modify_delete", "CONFLICT (modify/delete): "+p
		case mb == nil || !hasFile(mb, p):
			c.Type = "add_add"
		}
		if c.Type != "modify_delete" {
			c.Merged = "<<<<<<< " + target + "\n" + withNewline(ours) + "=======\n" + withNewline(theirs) + ">>>>>>> " + source + "\n"
		}
		out = append(out, c)
	}
	return out, nil
}

func hasFile(c *fakeCommit, p string) bool { _, ok := c.files[p]; return ok }

func withNewline(s string) string {
	if s != "" && !strings.HasSuffix(s, "\n") {
		return s + "\n"
	}
	return s
}

// ResolveConflicts: a merge commit of source into target, with res.Files
// in place of the conflicted paths, every one of which it must name.
func (g *FakeGit) ResolveConflicts(ctx context.Context, key RepoKey, res Resolve) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return "", err
	}
	tip, ok := r.branches[res.Target]
	if !ok {
		return "", notFound()
	}
	if tip != res.ExpectedTarget {
		return "", ErrRefConflict
	}
	src, err := r.resolve(res.Source)
	if err != nil {
		return "", err
	}
	tgt := r.commits[tip]
	files, conflicts := merge3(r.mergeBase(tgt, src), tgt, src)
	for _, p := range conflicts {
		if _, ok := res.Files[p]; !ok {
			return "", &MergeConflict{Paths: []string{p}}
		}
	}
	for p, c := range res.Files {
		if c == nil {
			delete(files, p)
		} else {
			files[p] = *c
		}
	}
	out := r.add(tgt.id, src.id, res.Message, files, res.Author.Date)
	r.branches[res.Target] = out.id
	r.gen++
	g.record(key.ID, r, "api", g.actor(ctx), RefUpdate{Name: "refs/heads/" + res.Target, Old: tip, New: out.id})
	return out.id, nil
}

// SignCommit gives a fake commit a signature over payload, and the
// committer email payload names, as a signed push would.
func (g *FakeGit) SignCommit(repo, id string, sig, payload []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.repos[repo].commits[id]
	c.sig = &SignedPayload{Signature: sig, Payload: payload}
	c.committer = signing.Committer(payload)
}

func (g *FakeGit) CommitSignatures(ctx context.Context, key RepoKey, ids []string) (map[string]SignedPayload, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return nil, err
	}
	out := map[string]SignedPayload{}
	for _, id := range ids {
		if c := r.commits[id]; c != nil && c.sig != nil {
			out[id] = *c.sig
		}
	}
	return out, nil
}

func (g *FakeGit) CommitMessages(_ context.Context, key RepoKey, ids []string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, id := range ids {
		if c := r.commits[id]; c != nil {
			out = append(out, c.message)
		}
	}
	return out, nil
}

func (g *FakeGit) ForgeKeys(context.Context) ([]signing.ForgeKey, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.Forge, nil
}

func (g *FakeGit) SpeculativeMerge(ctx context.Context, key RepoKey, target, expected string, entries []SpecEntry) ([]SpecResult, error) {
	g.mu.Lock()
	r, err := g.open(key.ID)
	if err != nil {
		g.mu.Unlock()
		return nil, err
	}
	tip, ok := r.branches[target]
	if !ok {
		g.mu.Unlock()
		return nil, notFound()
	}
	if tip != expected {
		g.mu.Unlock()
		return nil, ErrRefConflict
	}
	// Each entry merges onto the candidate so far, on a scratch branch.
	const scratch = "\x00speculative"
	cand := tip
	out := make([]SpecResult, len(entries))
	var pub []RefUpdate
	for i, e := range entries {
		src, err := r.resolve(e.Source)
		if err != nil {
			out[i] = SpecResult{Commit: cand, Skipped: true, Reason: "no such commit"}
			continue
		}
		if r.reach(r.commits[cand])[src.id] {
			out[i] = SpecResult{Commit: cand, UpToDate: true}
			continue
		}
		r.branches[scratch] = cand
		gen, logged := r.gen, len(g.log)
		g.mu.Unlock()
		c, err := g.Merge(ctx, key, Merge{Target: scratch, ExpectedTarget: cand, Source: e.Source, Method: e.Method,
			Message: e.Message, Author: e.Author})
		g.mu.Lock()
		r.gen, g.log = gen, g.log[:logged] // the scratch branch isn't a write
		var mc *MergeConflict
		switch {
		case errors.As(err, &mc):
			out[i] = SpecResult{Commit: cand, Skipped: true, Reason: "conflicts"}
			continue
		case err != nil:
			delete(r.branches, scratch)
			g.mu.Unlock()
			return nil, err
		}
		cand = c
		out[i] = SpecResult{Commit: cand}
		if e.Ref != "" {
			pub = append(pub, RefUpdate{Name: e.Ref, New: cand})
		}
	}
	delete(r.branches, scratch)
	if len(pub) > 0 {
		if r.refs == nil {
			r.refs = map[string]string{}
		}
		for _, u := range pub {
			r.refs[u.Name] = u.New
		}
		r.gen++
		g.record(key.ID, r, "api", g.actor(ctx), pub...)
	}
	g.mu.Unlock()
	return out, nil
}

func (g *FakeGit) CommitFiles(ctx context.Context, key RepoKey, c Commit) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return "", err
	}
	old := r.branches[c.Branch]
	if old != c.ExpectedTarget {
		return "", ErrRefConflict
	}
	tip, files := old, map[string]string{}
	if old == "" && c.StartPoint != "" {
		at, err := r.resolve(c.StartPoint)
		if err != nil {
			return "", err
		}
		tip = at.id
	}
	if tip != "" {
		files = maps.Clone(r.commits[tip].files)
	}
	refuse := func(format string, a ...any) (string, error) {
		return "", problem(http.StatusConflict, "failed_precondition", fmt.Sprintf(format, a...))
	}
	for p, v := range c.Files {
		if _, ok := files[p]; !ok {
			return "", notFound()
		}
		files[p] = v
	}
	for _, ch := range c.Changes {
		_, has := files[ch.Path]
		switch ch.Kind {
		case "create", "move":
			if has {
				return refuse("%s already exists", ch.Path)
			}
		default:
			if !has {
				return refuse("%s is not a file", ch.Path)
			}
		}
		switch ch.Kind {
		case "create", "update":
			files[ch.Path] = string(ch.Content)
		case "delete":
			delete(files, ch.Path)
		case "move":
			v, ok := files[ch.From]
			if !ok {
				return refuse("%s is not a file", ch.From)
			}
			delete(files, ch.From)
			files[ch.Path] = v
		}
	}
	out := r.add(tip, "", c.Message, files, c.Author.Date)
	r.branches[c.Branch] = out.id
	r.gen++
	g.record(key.ID, r, "api", g.actor(ctx), RefUpdate{Name: "refs/heads/" + c.Branch, Old: old, New: out.id})
	return out.id, nil
}

func toStats(fs []api.FileDiff) ([]api.FileStat, int64, int64) {
	out := make([]api.FileStat, len(fs))
	var add, del int64
	for i, f := range fs {
		out[i] = api.FileStat{Path: f.Path, Status: api.FileStatStatus(f.Status), Additions: f.Additions, Deletions: f.Deletions, Binary: f.Binary}
		add += int64(f.Additions)
		del += int64(f.Deletions)
	}
	return out, add, del
}

func (g *FakeGit) CompareView(_ context.Context, key RepoKey, base, head string, threeDot, mergeable bool) (api.CompareView, Pin, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return api.CompareView{}, Pin{}, err
	}
	b, h, mb, from, err := r.compare(base, head, threeDot)
	if err != nil {
		return api.CompareView{}, Pin{}, err
	}
	view := api.CompareView{BaseId: b.id, HeadId: h.id, DiffBaseId: from.id, Commits: []api.GitCommit{}}
	if mb != nil {
		view.MergeBaseId = mb.id
	}
	for _, x := range r.only(h, b) {
		view.Ahead++
		view.Commits = append(view.Commits, r.toAPI(x, false))
	}
	view.Behind = len(r.only(b, h))
	view.Files, view.Additions, view.Deletions = toStats(diff(from, h))
	if mergeable {
		_, conflicts := merge3(mb, b, h)
		view.Mergeable = api.MergeStatus{Mergeable: len(conflicts) == 0, ConflictedPaths: len(conflicts)}
	}
	return view, Pin{Generation: r.gen}, nil
}

func (g *FakeGit) CompareFiles(_ context.Context, key RepoKey, baseID, headID string, offset, limit int) ([]api.FileDiff, int, Pin, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return nil, 0, Pin{}, err
	}
	b, err := r.resolve(baseID)
	if err != nil {
		return nil, 0, Pin{}, err
	}
	h, err := r.resolve(headID)
	if err != nil {
		return nil, 0, Pin{}, err
	}
	all := diff(b, h)
	return all[min(offset, len(all)):min(offset+limit, len(all))], len(all), Pin{Generation: r.gen}, nil
}

func (g *FakeGit) Blame(_ context.Context, key RepoKey, ref, p string, from, to int) (api.BlameView, Pin, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, c, data, err := g.file(key.ID, ref, p)
	if err != nil {
		return api.BlameView{}, Pin{}, err
	}
	all := lines(data)
	if to == 0 || to > len(all) {
		to = len(all)
	}
	view := api.BlameView{CommitId: c.id, Path: p, Ranges: []api.BlameRange{}, Commits: []api.GitCommit{}, Truncated: to < len(all)}
	seen := map[string]bool{}
	for i := from; i <= to; i++ {
		// The oldest commit back from c in which line i already read the same.
		owner := c
		for x := c; x != nil; x = r.commits[x.parent] {
			if l := lines(x.files[p]); len(l) < i || l[i-1] != all[i-1] {
				break
			}
			owner = x
		}
		if n := len(view.Ranges); n > 0 && view.Ranges[n-1].CommitId == owner.id {
			view.Ranges[n-1].Count++
			view.Ranges[n-1].Lines = append(view.Ranges[n-1].Lines, all[i-1])
		} else {
			view.Ranges = append(view.Ranges, api.BlameRange{CommitId: owner.id, FirstLine: i, Count: 1, OrigFirstLine: i, Lines: []string{all[i-1]}})
		}
		if !seen[owner.id] {
			seen[owner.id] = true
			view.Commits = append(view.Commits, r.toAPI(owner, false))
		}
	}
	return view, Pin{Generation: r.gen}, nil
}

func (g *FakeGit) Generation(_ context.Context, key RepoKey) (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return 0, err
	}
	return r.gen, nil
}

// errInTransfer is gitdb's refusal of a write to a repo on offer.
var errInTransfer = problem(http.StatusConflict, "failed_precondition", "the repository is being transferred")

func (g *FakeGit) OfferTransfer(_ context.Context, key RepoKey, toOrg string) (time.Time, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return time.Time{}, err
	}
	if r.offered != "" {
		return time.Time{}, errInTransfer
	}
	r.offered = toOrg
	g.Transfers = append(g.Transfers, "offer "+key.ID+" -> "+toOrg)
	return time.Now().Add(7 * 24 * time.Hour), nil
}

func (g *FakeGit) AcceptTransfer(_ context.Context, key RepoKey, toOrg string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return err
	}
	if r.offered != toOrg {
		return problem(http.StatusNotFound, "not_found", "no transfer to that org")
	}
	g.Transfers = append(g.Transfers, "accept "+key.ID+" -> "+toOrg)
	_, name, _ := strings.Cut(r.path, "/")
	r.path, r.offered = toOrg+"/"+name, ""
	return nil
}

func (g *FakeGit) CancelTransfer(_ context.Context, key RepoKey, _ string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return err
	}
	if r.offered == "" {
		return problem(http.StatusNotFound, "not_found", "no transfer")
	}
	g.Transfers = append(g.Transfers, "cancel "+key.ID)
	r.offered = ""
	return nil
}

// Path is the repo's gitdb path, for tests.
func (g *FakeGit) Path(id string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r, ok := g.repos[id]; ok {
		return r.path
	}
	return ""
}

// page is a name-keyed page of refs: the fake's token is the last name returned.
func page(refs map[string]string, token string, limit int) ([]Ref, string) {
	names := make([]string, 0, len(refs))
	for n := range refs {
		if n > token {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	next := ""
	if len(names) > limit {
		names = names[:limit]
		next = names[limit-1]
	}
	out := make([]Ref, len(names))
	for i, n := range names {
		out[i] = Ref{Name: n, Commit: refs[n]}
	}
	return out, next
}

// ListTags: the fake's tags are lightweight, so a tag's date is its
// commit's. The page token is an offset.
func (g *FakeGit) ListTags(_ context.Context, key RepoKey, order, token string, limit int) ([]Tag, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return nil, "", err
	}
	all := make([]Tag, 0, len(r.tags))
	for n, id := range r.tags {
		all = append(all, Tag{Name: n, Target: id, CommitID: id, Created: r.commits[id].when})
	}
	sort.Slice(all, func(i, j int) bool {
		if order == "created" && !all[i].Created.Equal(all[j].Created) {
			return all[i].Created.After(all[j].Created)
		}
		return all[i].Name < all[j].Name
	})
	at, _ := strconv.Atoi(token)
	all = all[min(at, len(all)):]
	next := ""
	if len(all) > limit {
		all, next = all[:limit], strconv.Itoa(at+limit)
	}
	return all, next, nil
}

// Tag points a tag at a commit, as a push would.
func (g *FakeGit) Tag(repo, name, commit string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := g.repos[repo]
	r.tags[name] = commit
	r.gen++
}

// ListCommits walks first parents (the fake has no merges); its page token
// is the offset.
func (g *FakeGit) ListCommits(_ context.Context, key RepoKey, ref, p, token string, limit int) ([]api.GitCommit, string, Pin, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return nil, "", Pin{}, err
	}
	c, err := r.resolve(ref)
	if err != nil {
		return nil, "", Pin{}, err
	}
	skip := 0
	if token != "" {
		if skip, err = strconv.Atoi(token); err != nil {
			return nil, "", Pin{}, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
	}
	out, n := []api.GitCommit{}, 0
	for ; c != nil; c = r.commits[c.parent] {
		if p != "" && c.under(p) == r.commits[c.parent].under(p) {
			continue
		}
		if n++; n <= skip {
			continue
		}
		if len(out) == limit {
			return out, strconv.Itoa(skip + limit), Pin{Generation: r.gen}, nil
		}
		out = append(out, r.toAPI(c, false))
	}
	return out, "", Pin{Generation: r.gen}, nil
}

// CommitsSince is ListCommits from a commit, of those authored after.
func (g *FakeGit) CommitsSince(ctx context.Context, key RepoKey, commit string, after time.Time, token string, limit int) ([]api.GitCommit, string, error) {
	all, next, _, err := g.ListCommits(ctx, key, commit, "", token, limit)
	if err != nil {
		return nil, "", err
	}
	out := []api.GitCommit{}
	for _, c := range all {
		if c.Author.Date.After(after) {
			out = append(out, c)
		}
	}
	return out, next, nil
}

// FixtureWorkflows are the workflow files SeedWorkflows pushes: one with
// every kind of workflow_dispatch input and two schedules, one on push
// only, and one that doesn't parse.
var FixtureWorkflows = map[string]string{
	".github/workflows/ci.yml": `name: CI
on:
  push:
    branches: [main]
  schedule:
    - cron: '0 3 * * *'
    - cron: '30 */6 * * 1-5'
  workflow_dispatch:
    inputs:
      greeting:
        description: What to say
        type: string
        required: true
        default: hello
      verbose:
        description: Log more
        type: boolean
        default: false
      level:
        description: How hard to test
        type: choice
        options: [quick, full, exhaustive]
        default: quick
      shards:
        description: How many shards
        type: number
        default: 4
      deploy_to:
        description: Where to deploy
        type: environment
jobs:
  test:
    runs-on: linux
    steps:
      - run: echo "${{ inputs.greeting }}"
      - run: go test ./...
`,
	".github/workflows/lint.yml": `name: Lint
on: push
jobs:
  lint:
    runs-on: linux
    steps:
      - run: go vet ./...
`,
	".github/workflows/broken.yml": "name: Broken\non: push\njobs:\n  oops: [\n",
}

// SeedWorkflows pushes FixtureWorkflows to repo's main as the gitdb user
// who (for serve -fixture, so the workflows UI has something to show).
//
// Its generation is the time, so the push isn't taken for one a database
// kept from an earlier serve has seen (ref_events_seen).
func (g *FakeGit) SeedWorkflows(repo string, who int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.seeded < 0 {
		g.seeded = len(g.log)
	}
	r := g.repos[repo]
	r.gen = max(r.gen, time.Now().Unix())
	g.push(repo, "main", "Add workflows", FixtureWorkflows, who)
}

// History walks the fixture's commits as gitdb would, newest first by
// commit time, diffing each with its first parent's tree. It detects no
// renames.
func (g *FakeGit) History(_ context.Context, key RepoKey, commit string, n int, firstParent bool) ([]HistoryCommit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, err := g.open(key.ID)
	if err != nil {
		return nil, err
	}
	c, err := r.resolve(commit)
	if err != nil {
		return nil, err
	}
	var out []HistoryCommit
	queue, seen := []*fakeCommit{c}, map[string]bool{c.id: true}
	for len(queue) > 0 && len(out) < n {
		slices.SortStableFunc(queue, func(a, b *fakeCommit) int { return b.when.Compare(a.when) })
		c := queue[0]
		queue = queue[1:]
		parents := []string{c.parent}
		if c.parent2 != "" && !firstParent {
			parents = append(parents, c.parent2)
		}
		for _, p := range parents {
			if pc := r.commits[p]; pc != nil && !seen[p] {
				seen[p] = true
				queue = append(queue, pc)
			}
		}
		if c.parent2 != "" && !firstParent {
			continue
		}
		var before map[string]string
		if p := r.commits[c.parent]; p != nil {
			before = p.files
		}
		hc := HistoryCommit{ID: c.id}
		for path, body := range c.files {
			if old, ok := before[path]; !ok || old != body {
				hc.Changes = append(hc.Changes, PathChange{Path: path, Added: !ok})
			}
		}
		for path := range before {
			if _, ok := c.files[path]; !ok {
				hc.Changes = append(hc.Changes, PathChange{Path: path})
			}
		}
		slices.SortFunc(hc.Changes, func(a, b PathChange) int { return strings.Compare(a.Path, b.Path) })
		out = append(out, hc)
	}
	return out, nil
}

// FakeSSHKey is a key FakeGit has.
type FakeSSHKey struct {
	Owner, PublicKey, Fingerprint, Description string
	Scope                                      SSHKeyScope
}

// ProvisionUser implements gitSSHKeys.
func (g *FakeGit) ProvisionUser(_ context.Context, login string) (int64, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.UsersDown {
		return 0, "", errFakeUsersDown
	}
	name := strings.ToLower(login)
	if g.UserIDs == nil {
		g.UserIDs = map[string]int64{}
	}
	// As gitdb's: users and orgs share one namespace, and a user comes with
	// a personal org of the same name.
	if id, ok := g.UserIDs[name]; ok {
		if !slices.Contains(g.Orgs, name) {
			g.Orgs = append(g.Orgs, name)
		}
		return id, name, nil
	}
	if slices.Contains(g.Orgs, name) {
		return 0, "", problem(http.StatusNotFound, "not_found", "No user "+name+".")
	}
	g.nextID++
	g.UserIDs[name] = 1000 + g.nextID
	g.Orgs = append(g.Orgs, name)
	return g.UserIDs[name], name, nil
}

// AddSSHKey implements gitSSHKeys.
func (g *FakeGit) AddSSHKey(_ context.Context, owner, publicKey, description string, scope SSHKeyScope) (int64, error) {
	k, perr := parseSSHKey(publicKey)
	if perr != nil {
		return 0, perr
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, have := range g.SSHKeys {
		if have.Fingerprint == k.fingerprint {
			return 0, ErrSSHKeyExists
		}
	}
	if g.SSHKeys == nil {
		g.SSHKeys = map[int64]FakeSSHKey{}
	}
	g.nextID++
	g.SSHKeys[g.nextID] = FakeSSHKey{Owner: owner, PublicKey: k.line, Fingerprint: k.fingerprint, Description: description, Scope: scope}
	return g.nextID, nil
}

// OwnedSSHKeys implements gitSSHKeys.
func (g *FakeGit) OwnedSSHKeys(_ context.Context, owner string) ([]GitdbSSHKey, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []GitdbSSHKey
	for id, k := range g.SSHKeys {
		if k.Owner == owner {
			out = append(out, GitdbSSHKey{ID: id, Fingerprint: k.Fingerprint})
		}
	}
	return out, nil
}

// RevokeSSHKey implements gitSSHKeys.
func (g *FakeGit) RevokeSSHKey(_ context.Context, id int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.SSHKeys, id)
	return nil
}

// RepoProtection implements gitSecrets.
func (f *FakeGit) RepoProtection(_ context.Context, repo int64) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if l := f.Protection[repo]; l != "" {
		return l, nil
	}
	return "standard", nil
}

// SetRepoProtection implements gitSecrets.
func (f *FakeGit) SetRepoProtection(_ context.Context, repo int64, level string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Protection == nil {
		f.Protection = map[int64]string{}
	}
	f.Protection[repo] = level
	return level, nil
}

// SecretFindings implements gitSecrets.
func (f *FakeGit) SecretFindings(_ context.Context, repo int64, state string) ([]SecretFinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []SecretFinding
	for _, x := range f.Findings[repo] {
		if state == "" || x.State == state {
			out = append(out, x)
		}
	}
	return out, nil
}

// ResolveSecretFinding implements gitSecrets.
func (f *FakeGit) ResolveSecretFinding(_ context.Context, repo, id int64, state string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, x := range f.Findings[repo] {
		if x.ID == id {
			if x.State != "open" && x.State != "bypassed" {
				return ErrFindingClosed
			}
			f.Findings[repo][i].State = state
			return nil
		}
	}
	return &Problem{Status: http.StatusNotFound, Code: "not_found", Title: "Not Found"}
}

// CreateBypassApproval implements gitSecrets.
func (f *FakeGit) CreateBypassApproval(_ context.Context, _ int64, _ string, ttl time.Duration) (BypassApproval, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Approvals++
	id := fmt.Sprintf("apr_%d", f.Approvals)
	return BypassApproval{ID: id, PushOption: "gitdb.secret-bypass-approval=" + id, Expires: time.Now().Add(ttl)}, nil
}

// FakeSSHCA is an SSH CA FakeGit trusts.
type FakeSSHCA struct {
	PublicKey string
	Disabled  bool
}

// AddSSHCA implements gitSSHCAs.
func (g *FakeGit) AddSSHCA(_ context.Context, publicKey string) (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, have := range g.SSHCAs {
		if have.PublicKey == publicKey {
			return 0, ErrSSHCAExists
		}
	}
	if g.SSHCAs == nil {
		g.SSHCAs = map[int64]FakeSSHCA{}
	}
	g.nextID++
	g.SSHCAs[g.nextID] = FakeSSHCA{PublicKey: publicKey}
	return g.nextID, nil
}

// DisableSSHCA implements gitSSHCAs.
func (g *FakeGit) DisableSSHCA(_ context.Context, id int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if c, ok := g.SSHCAs[id]; ok {
		c.Disabled = true
		g.SSHCAs[id] = c
	}
	return nil
}

// Remotes are the fake's mirror remotes: a URL, and the fake repo (by
// Hagane id) it stands for.
func (g *FakeGit) SetRemote(url, repoID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.remotes == nil {
		g.remotes = map[string]string{}
	}
	g.remotes[url] = repoID
}

// MirrorCalls are the mirror runs made, as "fetch|push url as user@ref".
func (g *FakeGit) MirrorCalls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.mirrorCalls...)
}

// copyRefs makes to's branches and tags from's, and their commits.
func copyRefs(from, to *fakeRepo, prune bool) int {
	n := 0
	for id, c := range from.commits {
		to.commits[id] = c
	}
	for b, c := range from.branches {
		if to.branches[b] != c {
			to.branches[b] = c
			n++
		}
	}
	for t, c := range from.tags {
		if to.tags[t] != c {
			to.tags[t] = c
			n++
		}
	}
	if prune {
		for b := range to.branches {
			if _, ok := from.branches[b]; !ok {
				delete(to.branches, b)
				n++
			}
		}
	}
	if n > 0 {
		to.gen++
	}
	return n
}

func (g *FakeGit) mirror(kind string, key RepoKey, m MirrorRemote) (*fakeRepo, *fakeRepo, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.mirrorCalls = append(g.mirrorCalls, kind+" "+m.URL+" as "+m.Username+"@"+m.SecretRef)
	r, err := g.open(key.ID)
	if err != nil {
		return nil, nil, err
	}
	other := g.repos[g.remotes[m.URL]]
	if other == nil {
		return nil, nil, problem(http.StatusBadGateway, "mirror_failed", "The remote couldn't be reached.")
	}
	return r, other, nil
}

func (g *FakeGit) MirrorFetch(_ context.Context, key RepoKey, m MirrorRemote) (int, []string, error) {
	r, remote, err := g.mirror("fetch", key, m)
	if err != nil {
		return 0, nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return copyRefs(remote, r, m.Prune), nil, nil
}

func (g *FakeGit) MirrorPush(_ context.Context, key RepoKey, m MirrorRemote) (int, []string, error) {
	r, remote, err := g.mirror("push", key, m)
	if err != nil {
		return 0, nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return copyRefs(r, remote, m.Prune), nil, nil
}

// RepoSizes implements GitSizes: f.Sizes's, 0 for a repo it doesn't name.
func (f *FakeGit) RepoSizes(_ context.Context, ids []int64) (map[int64]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[int64]int64, len(ids))
	for _, id := range ids {
		out[id] = f.Sizes[id]
	}
	return out, nil
}

var errFakeUsersDown = errors.New("fake gitdb: unavailable")

// LinkIdentity implements gitUsers: linking again is a no-op, as gitdb's.
func (g *FakeGit) LinkIdentity(_ context.Context, user, issuer, subject string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.UsersDown {
		return errFakeUsersDown
	}
	if _, ok := g.UserIDs[strings.ToLower(user)]; !ok {
		return problem(http.StatusNotFound, "not_found", "No user "+user+".")
	}
	if g.Links == nil {
		g.Links = map[string]string{}
	}
	g.Links[issuer+" "+subject] = strings.ToLower(user)
	return nil
}

// Linked is the gitdb user issuer's subject is linked to, "" if none.
func (g *FakeGit) Linked(issuer, subject string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.Links[issuer+" "+subject]
}

// SetUsersDown makes ProvisionUser and LinkIdentity fail, or work again.
func (g *FakeGit) SetUsersDown(down bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.UsersDown = down
}

// UserID is the gitdb id of the user name, 0 if gitdb has none.
func (g *FakeGit) UserID(name string) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.UserIDs[name]
}
