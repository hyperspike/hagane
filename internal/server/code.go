package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/markup"
	"github.com/hyperspike/hagane/internal/signing"
)

// Git is what the code pages need from gitdb (spike 3): one method per
// page-shaped call of gitdb.git.v1. The forge's implementation is a thin
// mapping onto the gRPC client:
//
//	TreeView     ViewService.GetTreeView
//	BlobView     ViewService.GetBlobView
//	RawBlob      BlobService.GetBlob (streamed)
//	CommitView   CommitService.GetCommit ∥ DiffService.CommitDiff
//	CompareView  ViewService.GetCompareView
//	CompareFiles ViewService.GetCompareView's file list, then DiffService.CompareDiff
//	             with the page's paths (the list is cached by the two ids)
//	Blame        BlameService.Blame
//	ListCommits  CommitService.ListCommits (a path filter is literal)
//	ListTags     CommitService.ListTags (newest first, or by name)
//	Generation   PostgreSQL: the repo's last gitdb generation, from the ref event
//	             stream (no gitdb call)
//
// Every answer carries the generation gitdb served it at (Pin), which is what
// makes ETags cheap: see etagFor.
type Git interface {
	TreeView(ctx context.Context, repo RepoKey, ref, path, pageToken string, limit int, count bool) (api.TreeView, Pin, error)
	BlobView(ctx context.Context, repo RepoKey, ref, path string) (api.BlobView, Pin, error)
	RawBlob(ctx context.Context, repo RepoKey, ref, path string) (io.Reader, int64, Pin, error)
	CommitView(ctx context.Context, repo RepoKey, id string) (api.CommitView, Pin, error)
	CompareView(ctx context.Context, repo RepoKey, base, head string, threeDot, mergeable bool) (api.CompareView, Pin, error)
	CompareFiles(ctx context.Context, repo RepoKey, baseID, headID string, offset, limit int) ([]api.FileDiff, int, Pin, error)
	Blame(ctx context.Context, repo RepoKey, ref, path string, from, to int) (api.BlameView, Pin, error)
	ListCommits(ctx context.Context, repo RepoKey, ref, path, pageToken string, limit int) ([]api.GitCommit, string, Pin, error)
	// MirrorFetch fetches a pull mirror's refs from its remote, as Hagane
	// (MirrorService.FetchMirror); MirrorPush pushes the repo's to one
	// (MirrorService.PushMirror). Each says how many refs changed and the
	// refs refused, with why.
	MirrorFetch(ctx context.Context, repo RepoKey, m MirrorRemote) (changed int, rejected []string, err error)
	MirrorPush(ctx context.Context, repo RepoKey, m MirrorRemote) (changed int, rejected []string, err error)
	// CommitsSince is ListCommits from a commit, of those authored after a
	// time, merges left out: the contributor graphs' walk (D7).
	CommitsSince(ctx context.Context, repo RepoKey, commit string, after time.Time, pageToken string, limit int) ([]api.GitCommit, string, error)
	// History is up to n commits reachable from commit, commit included,
	// newest first by committer date, each with the paths it changed
	// against its first parent (renames detected). With firstParent it
	// walks first parents only, merges included, each merge the whole
	// change it brought; otherwise it walks every parent and leaves merges
	// out. The code graph reads it for files that change together.
	History(ctx context.Context, repo RepoKey, commit string, n int, firstParent bool) ([]HistoryCommit, error)
	ListTags(ctx context.Context, repo RepoKey, order, pageToken string, limit int) (tags []Tag, next string, err error)
	Generation(ctx context.Context, repo RepoKey) (int64, error)
	// Grep searches the files at revision, line by line (gitdb's
	// TreeService.Grep).
	Grep(ctx context.Context, repo RepoKey, revision string, q GrepQuery) (GrepResult, error)
	// Archive streams revision's whole tree as a tar archive (gitdb's
	// ArchiveService), and says which commit it resolved to. The graph
	// builder reads trees this way.
	Archive(ctx context.Context, repo RepoKey, revision string) (r io.ReadCloser, commit string, err error)
	// SourceArchive streams revision's files in format, each path after prefix.
	SourceArchive(ctx context.Context, repo RepoKey, revision string, format ArchiveFormat, prefix string) (io.ReadCloser, error)
	// Languages are revision's languages by bytes, largest first, vendored,
	// generated and binary files left out (RepositoryService.Languages);
	// "" is the default branch.
	Languages(ctx context.Context, repo RepoKey, revision string) ([]Language, error)

	// Repos and refs:
	//
	//	CreateRepo    AdminService.CreateRepo, then OperationService.CommitFiles
	//	              for auto_init
	//	RenameRepo    AdminService.RenameRepo (within the org; the old path
	//	              redirects for redirect, 0 for not at all)
	//	SetHead       RepositoryService.SetHead
	//	ListBranches  RefService.ListRefs (prefix refs/heads/, paginated)
	//	Branch        RefService.FindBranch
	//	UpdateRefs    RefService.UpdateRefs: one transaction, each update a
	//	              compare-and-set on its old value
	CreateRepo(ctx context.Context, repo NewRepo) (gitdbID int64, err error)
	// CreateOrg creates an org (by its gitdb name), as the service account;
	// one that exists already is no error.
	CreateOrg(ctx context.Context, name string) error
	// Fork forks src into gitdb org as name, sharing its object pool, for
	// the Hagane repo id, and returns the fork's gitdb id.
	Fork(ctx context.Context, src RepoKey, id, org, name string) (gitdbID int64, err error)
	RenameRepo(ctx context.Context, repo RepoKey, to string, redirect time.Duration) error
	SetHead(ctx context.Context, repo RepoKey, branch string) error
	ListBranches(ctx context.Context, repo RepoKey, pageToken string, limit int) (refs []Ref, next string, err error)
	Branch(ctx context.Context, repo RepoKey, name string) (commit string, ok bool, err error)
	// ResolveCommit is the commit a revision names, through an annotated
	// tag, if there is one: CommitService.GetCommit.
	ResolveCommit(ctx context.Context, repo RepoKey, revision string) (commit string, ok bool, err error)
	// Ref is a full ref's target (refs/pull/N/head), if it exists; an
	// annotated tag's is the tag object.
	Ref(ctx context.Context, repo RepoKey, full string) (commit string, ok bool, err error)
	UpdateRefs(ctx context.Context, repo RepoKey, updates ...RefUpdate) error

	// Merge merges m.Source into the branch m.Target, which must be at
	// m.ExpectedTarget (ErrRefConflict when it isn't), as the request's
	// user: OperationService.MergeBranch. It returns the target's new tip,
	// or a *MergeConflict when the two don't merge (or, fast_forward,
	// when the target isn't in the source).
	Merge(ctx context.Context, repo RepoKey, m Merge) (commit string, err error)

	// CommitFiles commits c.Files (path to new content) on the branch
	// c.Branch, which must be at c.ExpectedTarget (ErrRefConflict when it
	// isn't), as the request's user: OperationService.CommitFiles. Each
	// path must exist. c.Changes makes any other change, and c.StartPoint
	// a new branch. It returns the new tip.
	CommitFiles(ctx context.Context, repo RepoKey, c Commit) (commit string, err error)
	// CommitSignatures reads the signatures of commits (at most 1000):
	// each signed one's signature and what it signs. CommitService.GetCommits
	// with include_signature.
	CommitSignatures(ctx context.Context, repo RepoKey, ids []string) (map[string]SignedPayload, error)
	// CommitMessages reads commits' whole messages (at most 1000), in the
	// order gitdb answers: CommitService.GetCommits.
	CommitMessages(ctx context.Context, repo RepoKey, ids []string) ([]string, error)
	// ForgeKeys are gitdb's own signing keys, which sign what Hagane's
	// writes make: AdminService.ListSigningKeys.
	ForgeKeys(ctx context.Context) ([]signing.ForgeKey, error)
	// ListConflicts says how merging source into target conflicts, with
	// each text conflict's merged file: ConflictService.ListConflicts.
	ListConflicts(ctx context.Context, repo RepoKey, target, source string) ([]Conflict, error)
	// ResolveConflicts merges r.Source into the branch r.Target (at
	// r.ExpectedTarget) with r.Files for the conflicted paths, as the
	// request's user: OperationService.ResolveConflicts.
	ResolveConflicts(ctx context.Context, repo RepoKey, r Resolve) (commit string, err error)
	// SpeculativeMerge builds a merge-queue batch on target's tip (which
	// must be expected): candidate i is the tip with entries 0..i merged,
	// skipping those that conflict, each published at its entry's Ref. The
	// target never moves. OperationService.SpeculativeMerge.
	SpeculativeMerge(ctx context.Context, repo RepoKey, target, expected string, entries []SpecEntry) ([]SpecResult, error)

	// StreamRefUpdates sends fn every committed ref transaction after
	// cursor (none: from now on), in batches with the cursor to resume
	// after them, as the service account: EventService.StreamRefUpdates.
	// It returns when ctx ends, fn fails, or the stream does (the fake's
	// ends once it has caught up). ErrCursorLost: start again from now.
	StreamRefUpdates(ctx context.Context, cursor string, fn func(events []RefEvent, cursor string) error) error

	// Transfers (AdminService, as the service account): an offer makes the
	// repo read-only until it is accepted, cancelled or lapses (expires);
	// once accepted, gitdb moves it to toOrg under its own name.
	OfferTransfer(ctx context.Context, repo RepoKey, toOrg string) (expires time.Time, err error)
	AcceptTransfer(ctx context.Context, repo RepoKey, toOrg string) error
	CancelTransfer(ctx context.Context, repo RepoKey, org string) error
}

// RepoKey names a repo to gitdb: Hagane's id, and gitdb's own id once the
// repo exists there.
type RepoKey struct {
	ID      string
	GitdbID int64
}

// GrepQuery is what Grep looks for: Pattern is a POSIX extended regular
// expression, or a fixed string with Fixed; Paths limit the search to
// those paths and what is under them; Max caps the matches (0: 1000).
type GrepQuery struct {
	Pattern           string
	Fixed, IgnoreCase bool
	Paths             []string
	Max               int
}

// GrepLine is one matching line, its number counted from 1.
type GrepLine struct {
	Path string
	Line int
	Text string
}

// GrepResult is Grep's matches, in path and line order; Truncated says
// the search stopped at Max or its time cap.
type GrepResult struct {
	Matches   []GrepLine
	Truncated bool
}

// NewRepo is a repo to create in gitdb. Org and Name are gitdb's (see
// GitdbName); Author signs the auto_init commit.
type NewRepo struct {
	ID, Org, Name, ObjectFormat, DefaultBranch string
	AutoInit                                   bool
	Author                                     api.Signature
}

// MirrorRemote is a mirror's remote: its URL, and the credential gitdb
// reads from its secret store (SecretRef) as Username.
type MirrorRemote struct {
	URL, Username, SecretRef string
	KnownHosts               []string
	Prune                    bool
}

// Ref is a branch and its commit.
type Ref struct{ Name, Commit string }

// Merge is a merge to make. Method is merge (a merge commit), squash,
// rebase (the source's commits replayed onto the target), fast_forward,
// or rebase_onto_source (the target's own commits replayed onto the
// source: a pull request's "update branch by rebase"). Message is the
// merge or squash commit's.
type Merge struct {
	Target, ExpectedTarget, Source, Method, Message string
	Author                                          api.Signature
	// SourceRepo resolves Source in another repo of the fork network.
	SourceRepo *RepoKey
	// Upstream, for rebase_onto_source only, is a commit whose history
	// isn't replayed: git rebase --onto Source Upstream. A restack after
	// the pull request below was squashed sets it to that one's old head.
	Upstream string
}

// SpecEntry is one pull request in a speculative batch: its head commit,
// how to merge it, and the full ref its candidate is published at.
type SpecEntry struct {
	Source, Method, Message, Ref string
	Author                       api.Signature
}

// SpecResult is an entry's candidate: the base with every entry so far
// merged. A skipped one (a conflict, say) is the previous candidate.
type SpecResult struct {
	Commit   string
	Skipped  bool
	Reason   string
	UpToDate bool
}

// Commit is a commit of whole files to a branch.
type Commit struct {
	Branch, ExpectedTarget, Message string
	Author                          api.Signature
	// StartPoint starts Branch, which mustn't exist then (ExpectedTarget is
	// ""); with neither, the commit is the branch's first, of no parent.
	StartPoint string
	// Files are new contents for regular files the branch has; Changes is
	// for anything else, in order.
	Files   map[string]string
	Changes []FileChange
}

// FileChange is one change to a commit's tree: create, update (Content and
// Executable), delete, or move (From to Path, as it is).
type FileChange struct {
	Kind, Path, From string
	Content          []byte
	Executable       bool
}

// Conflict is one conflicted path of a merge: Type is the API's
// (content, modify_delete, add_add, rename, file_directory, binary,
// other); Merged the file with conflict markers, for content and add_add.
type Conflict struct {
	Path, Type, Message string
	Merged              string
	TooLarge            bool
}

// SignedPayload is a commit's signature and the bytes it signs.
type SignedPayload struct{ Signature, Payload []byte }

// Resolve is a conflicted merge with the caller's contents: Files maps
// each conflicted path to its content, nil to delete it.
type Resolve struct {
	Target, ExpectedTarget, Source, Message string
	Author                                  api.Signature
	Files                                   map[string]*string
}

// MergeConflict is a merge that doesn't apply: the paths that conflict,
// or none when a fast-forward isn't one.
type MergeConflict struct{ Paths []string }

func (e *MergeConflict) Error() string {
	if len(e.Paths) == 0 {
		return "not a fast-forward"
	}
	return "merge conflict in " + strings.Join(e.Paths, ", ")
}

// RefUpdate moves a branch from Old to New. Old "" means the branch must
// not exist; New "" deletes it.
// RefUpdate is one ref's compare-and-set: a branch by name, or with Full a
// full ref name (refs/pull/N/head). Source takes New from another repo of
// the fork network, copying in what this one lacks.
type RefUpdate struct {
	Name, Old, New string
	Full           bool
	Source         *RepoKey
}

// RefEvent is one committed ref transaction: one generation of a repo
// (by gitdb id; the fake names Hagane's), its changes by full ref name,
// and who made them, by gitdb principal id.
type RefEvent struct {
	Repo                 RepoKey
	Generation           int64
	Updates              []RefUpdate
	Principal, ActingFor int64
	Via                  string // git or api
	At                   time.Time
}

// ErrCursorLost is a stream cursor gitdb can no longer resume from.
var ErrCursorLost = errors.New("gitdb: the ref stream's cursor is lost")

// ErrRefConflict is a lost compare-and-set: some branch wasn't at its Old.
var ErrRefConflict = errors.New("ref conflict")

// Pin is the gitdb generation an answer was served at.
type Pin struct{ Generation int64 }

var commitID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// immutable says a read names only commit ids, so its answer never changes.
func immutable(refs ...string) bool {
	for _, r := range refs {
		if !commitID.MatchString(r) {
			return false
		}
	}
	return true
}

// Caching. A read that names a branch or tag answers for the repo's generation,
// so its ETag is the generation plus a digest of the request: revalidating
// costs one PostgreSQL read and no gitdb call. A read that names commit ids
// only can never change, so it is cached for good and revalidated without
// even that. Both are private: what a caller may read is per caller.
const (
	cacheRevalidate = "private, no-cache"
	cacheImmutable  = "private, max-age=31536000, immutable"
)

func digest(op string, parts ...string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s", op, strings.Join(parts, "\x00"))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// etagFor is a read's ETag and Cache-Control. gen is ignored for immutable
// reads.
func etagFor(gen int64, fixed bool, op string, parts ...string) (etag, cache string) {
	if fixed {
		return `"c.` + digest(op, parts...) + `"`, cacheImmutable
	}
	return `"g` + strconv.FormatInt(gen, 10) + "." + digest(op, parts...) + `"`, cacheRevalidate
}

// notModified answers If-None-Match before any gitdb call: for an immutable
// read from the request alone, otherwise from the repo's generation.
func (s *Server) notModified(ctx context.Context, repo RepoKey, ifNoneMatch string, fixed bool, op string, parts ...string) (string, bool, error) {
	if ifNoneMatch == "" {
		return "", false, nil
	}
	var gen int64
	if !fixed {
		var err error
		if gen, err = s.git.Generation(ctx, repo); err != nil {
			return "", false, gitError(err)
		}
	}
	etag, _ := etagFor(gen, fixed, op, parts...)
	for _, t := range strings.Split(ifNoneMatch, ",") {
		if strings.TrimSpace(t) == etag {
			return etag, true, nil
		}
	}
	return "", false, nil
}

// checkPath refuses what gitdb would: empty, "." and ".." segments.
func checkPath(p string) error {
	if p == "" {
		return nil
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." || strings.ContainsRune(part, 0) {
			return problem(http.StatusBadRequest, "invalid_path", "Paths are relative, with no empty, . or .. segments.")
		}
	}
	return nil
}

// pageOf decodes a code page cursor: an offset into a list that the
// request's ids (or generation) pin.
func pageOf(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	v, err := decodeCursor(cursor)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
	}
	return n, nil
}

func (s *Server) GetTree(ctx context.Context, req api.GetTreeRequestObject) (api.GetTreeResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	if err := checkPath(p.Path); err != nil {
		return nil, err
	}
	token, err := cursorOr(p.Cursor)
	if err != nil {
		return nil, err
	}
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	if hid.HiddenDir(p.Path) {
		return nil, hiddenNotFound()
	}
	parts := hiddenParts(hid, []string{p.Ref, p.Path, p.Cursor, strconv.Itoa(limitOr(p.Limit)), strconv.FormatBool(p.CountCommits)})
	fixed := immutable(p.Ref)
	if etag, ok, err := s.notModified(ctx, r.key(), p.IfNoneMatch, fixed, "tree", parts...); err != nil || ok {
		return api.GetTree304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	view, pin, err := s.git.TreeView(ctx, r.key(), p.Ref, p.Path, token, limitOr(p.Limit), p.CountCommits)
	if err != nil {
		return nil, gitError(err)
	}
	if hid != nil {
		n := len(view.Entries)
		view.Entries = slices.DeleteFunc(view.Entries, func(e api.TreeEntry) bool { return hiddenEntry(hid, e) })
		view.HiddenEntries = n - len(view.Entries)
		// The total is the directory's, over every page.
		all := view.HiddenEntries
		if token != "" || view.NextCursor != "" {
			if all, err = s.hiddenTreeEntries(ctx, hid, r.key(), view.CommitId, p.Path); err != nil {
				return nil, gitError(err)
			}
		}
		view.TotalEntries -= all
		if view.Readme.Path != "" && hid.Hidden(view.Readme.Path) {
			view.Readme = api.FileContent{}
		}
	}
	// gitdb's page token, wrapped so clients see one kind of cursor.
	if view.NextCursor != "" {
		view.NextCursor = encodeCursor(view.NextCursor)
	}
	etag, cache := etagFor(pin.Generation, fixed, "tree", parts...)
	return api.GetTree200JSONResponse{Body: view, Headers: api.GetTree200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

func (s *Server) GetBlob(ctx context.Context, req api.GetBlobRequestObject) (api.GetBlobResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	if err := checkPath(p.Path); err != nil {
		return nil, err
	}
	if hid, err := s.hidden(ctx); err != nil {
		return nil, err
	} else if hid.Hidden(p.Path) {
		return nil, hiddenNotFound()
	}
	fixed := immutable(p.Ref)
	parts := []string{p.Ref, p.Path}
	if p.Highlight {
		parts = append(parts, "highlight")
	}
	if etag, ok, err := s.notModified(ctx, r.key(), p.IfNoneMatch, fixed, "blob", parts...); err != nil || ok {
		return api.GetBlob304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	view, pin, err := s.git.BlobView(ctx, r.key(), p.Ref, p.Path)
	if err != nil {
		return nil, gitError(err)
	}
	if p.Highlight && !view.File.Binary && view.File.Encoding == "utf-8" {
		if lines, ok := s.highlighted(ctx, "blob", p.Path, view.Language, view.File.Content, func() ([][][2]string, bool) {
			return markup.Highlight(p.Path, view.Language, view.File.Content)
		}); ok {
			view.Highlight = runs(lines)
		}
	}
	etag, cache := etagFor(pin.Generation, fixed, "blob", parts...)
	return api.GetBlob200JSONResponse{Body: view, Headers: api.GetBlob200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

func (s *Server) GetRawBlob(ctx context.Context, req api.GetRawBlobRequestObject) (api.GetRawBlobResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	if err := checkPath(p.Path); err != nil {
		return nil, err
	}
	if hid, err := s.hidden(ctx); err != nil {
		return nil, err
	} else if hid.Hidden(p.Path) {
		return nil, hiddenNotFound()
	}
	fixed := immutable(p.Ref)
	if etag, ok, err := s.notModified(ctx, r.key(), p.IfNoneMatch, fixed, "raw", p.Ref, p.Path); err != nil || ok {
		return api.GetRawBlob304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	body, size, pin, err := s.git.RawBlob(ctx, r.key(), p.Ref, p.Path)
	if err != nil {
		return nil, gitError(err)
	}
	etag, cache := etagFor(pin.Generation, fixed, "raw", p.Ref, p.Path)
	return rawBlob{api.GetRawBlob200ApplicationoctetStreamResponse{Body: body, ContentLength: size,
		Headers: api.GetRawBlob200ResponseHeaders{ETag: etag, CacheControl: cache}}}, nil
}

// rawBlob adds the headers that keep a file's bytes inert on the forge's own
// origin until the user-content domain exists (README §4.7).
type rawBlob struct {
	api.GetRawBlob200ApplicationoctetStreamResponse
}

func (b rawBlob) VisitGetRawBlobResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	return b.GetRawBlob200ApplicationoctetStreamResponse.VisitGetRawBlobResponse(w)
}

func (s *Server) GetCommit(ctx context.Context, req api.GetCommitRequestObject) (api.GetCommitResponseObject, error) {
	r := s.repoFrom(ctx)
	kp, err := keysPart(ctx, r)
	if err != nil {
		return nil, err
	}
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	parts := hiddenParts(hid, []string{req.Sha, kp})
	if req.Params.Highlight {
		parts = append(parts, "highlight")
	}
	if etag, ok, err := s.notModified(ctx, r.key(), req.Params.IfNoneMatch, true, "commit", parts...); err != nil || ok {
		return api.GetCommit304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	view, _, err := s.git.CommitView(ctx, r.key(), req.Sha)
	if err != nil {
		return nil, gitError(err)
	}
	view.Files, view.HiddenFiles = dropHidden(hid, view.Files, diffPaths)
	if req.Params.Highlight {
		s.highlightDiffs(ctx, view.Files)
	}
	one := []api.GitCommit{view.Commit}
	s.verifyCommits(ctx, r, one, kp)
	view.Commit = one[0]
	etag, cache := etagFor(0, true, "commit", parts...)
	cache = signedCache(cache, one)
	return api.GetCommit200JSONResponse{Body: view, Headers: api.GetCommit200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

func (s *Server) CompareCommits(ctx context.Context, req api.CompareCommitsRequestObject) (api.CompareCommitsResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	kp, err := keysPart(ctx, r)
	if err != nil {
		return nil, err
	}
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	parts := hiddenParts(hid, []string{p.Base, p.Head, strconv.FormatBool(p.ThreeDot), strconv.FormatBool(p.Mergeable), kp})
	fixed := immutable(p.Base, p.Head)
	if etag, ok, err := s.notModified(ctx, r.key(), p.IfNoneMatch, fixed, "compare", parts...); err != nil || ok {
		return api.CompareCommits304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	view, pin, err := s.git.CompareView(ctx, r.key(), p.Base, p.Head, p.ThreeDot, p.Mergeable)
	if err != nil {
		return nil, gitError(err)
	}
	if err := s.hideCompare(ctx, hid, r.key(), p.Base, p.Head, &view); err != nil {
		return nil, gitError(err)
	}
	s.verifyCommits(ctx, r, view.Commits, kp)
	etag, cache := etagFor(pin.Generation, fixed, "compare", parts...)
	cache = signedCache(cache, view.Commits)
	return api.CompareCommits200JSONResponse{Body: view, Headers: api.CompareCommits200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

func (s *Server) ListCompareFiles(ctx context.Context, req api.ListCompareFilesRequestObject) (api.ListCompareFilesResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	offset, err := pageOf(p.Cursor)
	if err != nil {
		return nil, err
	}
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	parts := hiddenParts(hid, []string{p.BaseId, p.HeadId, p.Cursor, strconv.Itoa(limitOr(p.Limit))})
	if p.Highlight {
		parts = append(parts, "highlight")
	}
	if etag, ok, err := s.notModified(ctx, r.key(), p.IfNoneMatch, true, "compare-files", parts...); err != nil || ok {
		return api.ListCompareFiles304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	files, total, _, err := s.git.CompareFiles(ctx, r.key(), p.BaseId, p.HeadId, offset, limitOr(p.Limit))
	if err != nil {
		return nil, gitError(err)
	}
	got := len(files)
	var dropped int
	files, dropped = dropHidden(hid, files, diffPaths)
	if p.Highlight {
		s.highlightDiffs(ctx, files)
	}
	page := api.FileDiffPage{BaseId: p.BaseId, HeadId: p.HeadId, Files: files, HiddenFiles: dropped}
	if end := offset + got; end < total {
		page.NextCursor = encodeCursor(strconv.Itoa(end))
	}
	etag, cache := etagFor(0, true, "compare-files", parts...)
	return api.ListCompareFiles200JSONResponse{Body: page, Headers: api.ListCompareFiles200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

func (s *Server) GetBlame(ctx context.Context, req api.GetBlameRequestObject) (api.GetBlameResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	if err := checkPath(p.Path); err != nil {
		return nil, err
	}
	from := max(p.FromLine, 1)
	to := p.ToLine
	if to != 0 && (to < from || to-from >= 5000) {
		return nil, problem(http.StatusBadRequest, "invalid_range", "to_line must be from from_line to from_line+4999.")
	}
	if hid, err := s.hidden(ctx); err != nil {
		return nil, err
	} else if hid.Hidden(p.Path) {
		return nil, hiddenNotFound()
	}
	parts := []string{p.Ref, p.Path, strconv.Itoa(from), strconv.Itoa(to)}
	if p.Highlight {
		parts = append(parts, "highlight")
	}
	fixed := immutable(p.Ref)
	if etag, ok, err := s.notModified(ctx, r.key(), p.IfNoneMatch, fixed, "blame", parts...); err != nil || ok {
		return api.GetBlame304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	view, pin, err := s.git.Blame(ctx, r.key(), p.Ref, p.Path, from, to)
	if err != nil {
		return nil, gitError(err)
	}
	if p.Highlight {
		s.highlightBlame(ctx, &view)
	}
	etag, cache := etagFor(pin.Generation, fixed, "blame", parts...)
	return api.GetBlame200JSONResponse{Body: view, Headers: api.GetBlame200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

func (s *Server) ListCommits(ctx context.Context, req api.ListCommitsRequestObject) (api.ListCommitsResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	if err := checkPath(p.Path); err != nil {
		return nil, err
	}
	token, err := cursorOr(p.Cursor)
	if err != nil {
		return nil, err
	}
	kp, err := keysPart(ctx, r)
	if err != nil {
		return nil, err
	}
	// A hidden path's history says when it changed, and by whom.
	if p.Path != "" {
		if hid, err := s.hidden(ctx); err != nil {
			return nil, err
		} else if hid.Hidden(p.Path) || hid.HiddenDir(p.Path) {
			return nil, hiddenNotFound()
		}
	}
	parts := []string{p.Ref, p.Path, p.Cursor, strconv.Itoa(limitOr(p.Limit)), kp}
	fixed := immutable(p.Ref)
	if etag, ok, err := s.notModified(ctx, r.key(), p.IfNoneMatch, fixed, "commits", parts...); err != nil || ok {
		return api.ListCommits304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	commits, next, pin, err := s.git.ListCommits(ctx, r.key(), p.Ref, p.Path, token, limitOr(p.Limit))
	if err != nil {
		return nil, gitError(err)
	}
	page := api.CommitPage{Items: commits}
	if page.Items == nil {
		page.Items = []api.GitCommit{}
	}
	s.verifyCommits(ctx, r, page.Items, kp)
	if next != "" {
		page.NextCursor = encodeCursor(next)
	}
	etag, cache := etagFor(pin.Generation, fixed, "commits", parts...)
	cache = signedCache(cache, page.Items)
	return api.ListCommits200JSONResponse{Body: page, Headers: api.ListCommits200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

// Language is one of Languages: its bytes, and their share of all, 0 to 1.
type Language struct {
	Name  string
	Bytes int64
	Share float64
}

// Tag is one tag of ListTags.
type Tag struct {
	Name, Target string
	Annotated    bool
	CommitID     string // "" when it points at a tree or blob
	Created      time.Time
}

func (s *Server) ListTags(ctx context.Context, req api.ListTagsRequestObject) (api.ListTagsResponseObject, error) {
	token, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	order := string(api.Created)
	if req.Params.Sort != "" {
		order = string(req.Params.Sort)
	}
	tags, next, err := s.git.ListTags(ctx, s.repoFrom(ctx).key(), order, token, limitOr(req.Params.Limit))
	if err != nil {
		return nil, gitError(err)
	}
	page := api.TagPage{Items: make([]api.Tag, 0, len(tags))}
	for _, t := range tags {
		page.Items = append(page.Items, api.Tag{Name: t.Name, Target: t.Target, Annotated: t.Annotated, CommitId: t.CommitID, Created: t.Created})
	}
	if next != "" {
		page.NextCursor = encodeCursor(next)
	}
	return api.ListTags200JSONResponse(page), nil
}

func (s *Server) GetRenderedFile(ctx context.Context, req api.GetRenderedFileRequestObject) (api.GetRenderedFileResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	if err := checkPath(p.Path); err != nil {
		return nil, err
	}
	if hid, err := s.hidden(ctx); err != nil {
		return nil, err
	} else if hid.Hidden(p.Path) {
		return nil, hiddenNotFound()
	}
	nb := markup.IsNotebook(p.Path)
	if !markup.IsMarkdown(p.Path) && !nb {
		return nil, problem(http.StatusBadRequest, "not_renderable", "Only Markdown files and Jupyter notebooks are rendered.")
	}
	// The links in the HTML name the API's mount, so the ETag does too.
	parts := []string{p.Ref, p.Path, mountFrom(ctx)}
	fixed := immutable(p.Ref)
	if etag, ok, err := s.notModified(ctx, r.key(), p.IfNoneMatch, fixed, "rendered", parts...); err != nil || ok {
		return api.GetRenderedFile304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	if nb {
		return s.renderNotebook(ctx, r, p, fixed, parts)
	}
	view, pin, err := s.git.BlobView(ctx, r.key(), p.Ref, p.Path)
	if err != nil {
		return nil, gitError(err)
	}
	if view.File.Truncated || view.File.Binary || view.File.Encoding != "utf-8" {
		return nil, problem(http.StatusBadRequest, "not_renderable", "The file is too large, or not text, to render.")
	}
	ref := p.Ref
	if ref == "" {
		ref = r.DefaultBranch
	}
	dir := path.Dir(p.Path)
	if dir == "." {
		dir = ""
	}
	html, err := s.render(ctx, view.File.Content, markup.Base{Owner: r.Owner, Repo: r.Name, Ref: ref, Dir: dir,
		Raw: mountFrom(ctx) + "/repos/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Name) + "/raw"})
	if err != nil {
		return nil, internalError(err)
	}
	etag, cache := etagFor(pin.Generation, fixed, "rendered", parts...)
	return api.GetRenderedFile200JSONResponse{Body: api.RenderedFile{Path: p.Path, CommitId: view.CommitId, Html: html},
		Headers: api.GetRenderedFile200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

// runs is markup's highlight as the API's.
func runs(lines [][][2]string) [][]api.HighlightRun {
	out := make([][]api.HighlightRun, len(lines))
	for i, l := range lines {
		out[i] = make([]api.HighlightRun, len(l))
		for j, r := range l {
			out[i][j] = api.HighlightRun{r[0], r[1]}
		}
	}
	return out
}

// highlightDiffs adds syntax runs to each patch.
func (s *Server) highlightDiffs(ctx context.Context, files []api.FileDiff) {
	for i := range files {
		if files[i].Patch == "" {
			continue
		}
		f := &files[i]
		if hl, ok := s.highlighted(ctx, "patch", f.Path, "", f.Patch, func() ([][][2]string, bool) {
			return markup.HighlightPatch(f.Path, f.Patch)
		}); ok {
			files[i].Highlight = runs(hl)
		}
	}
}

// highlightBlame adds syntax runs to each range, the file's lines read in
// order as one text.
func (s *Server) highlightBlame(ctx context.Context, view *api.BlameView) {
	var lines []string
	for _, r := range view.Ranges {
		lines = append(lines, r.Lines...)
	}
	hl, ok := s.highlighted(ctx, "lines", view.Path, "", strings.Join(lines, "\n"), func() ([][][2]string, bool) {
		return markup.HighlightLines(view.Path, "", lines)
	})
	if !ok || len(hl) != len(lines) {
		return
	}
	at := 0
	for i := range view.Ranges {
		n := len(view.Ranges[i].Lines)
		view.Ranges[i].Highlight = runs(hl[at : at+n])
		at += n
	}
}

// HistoryCommit is a commit History lists.
type HistoryCommit struct {
	ID      string
	Changes []PathChange
}

// PathChange is a path a commit changed against its first parent: From
// is the path it was renamed from, and Added says the parent lacked it.
type PathChange struct {
	Path, From string
	Added      bool
}

// GetLanguages: an empty repo's default branch doesn't exist yet, and it
// has no languages rather than no revision.
func (s *Server) GetLanguages(ctx context.Context, req api.GetLanguagesRequestObject) (api.GetLanguagesResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	fixed := immutable(p.Ref)
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	parts := hiddenParts(hid, []string{p.Ref})
	if etag, ok, err := s.notModified(ctx, r.key(), p.IfNoneMatch, fixed, "languages", parts...); err != nil || ok {
		return api.GetLanguages304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	gen, err := s.git.Generation(ctx, r.key())
	if err != nil {
		return nil, gitError(err)
	}
	out := api.Languages{Languages: []api.Language{}}
	empty, rev := false, p.Ref
	if p.Ref == "" {
		tip, ok, err := s.git.Branch(ctx, r.key(), r.DefaultBranch)
		if err != nil {
			return nil, gitError(err)
		}
		// The default branch's tip, read by its id, so that the stats can
		// be cached by it.
		empty, rev = !ok, tip
	}
	if !empty && hid != nil {
		// An agent's: gitdb's count takes no paths (languages_hidden.go).
		commit, ok, err := s.git.ResolveCommit(ctx, r.key(), rev)
		if err != nil {
			return nil, gitError(err)
		}
		if !ok {
			return nil, notFound()
		}
		if out.Languages, err = s.hiddenLanguages(ctx, hid, r.key(), commit); err != nil {
			return nil, err
		}
	} else if !empty {
		langs, err := s.git.Languages(ctx, r.key(), rev)
		if err != nil {
			return nil, gitError(err)
		}
		for _, l := range langs {
			out.Languages = append(out.Languages, api.Language{Name: l.Name, Bytes: l.Bytes, Share: l.Share})
		}
	}
	etag, cache := etagFor(gen, fixed, "languages", parts...)
	return api.GetLanguages200JSONResponse{Body: out, Headers: api.GetLanguages200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

// renderNotebook is getRenderedFile's for a Jupyter notebook
// (docs/design/everyday.md, D7): up to markup.MaxNotebook, read whole.
func (s *Server) renderNotebook(ctx context.Context, r *repoRow, p api.GetRenderedFileParams, fixed bool, parts []string) (api.GetRenderedFileResponseObject, error) {
	ref := p.Ref
	if ref == "" {
		ref = r.DefaultBranch
	}
	commit, ok, err := s.git.ResolveCommit(ctx, r.key(), ref)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return nil, notFound()
	}
	body, size, pin, err := s.git.RawBlob(ctx, r.key(), commit, p.Path)
	if err != nil {
		return nil, gitError(err)
	}
	if c, ok := body.(io.Closer); ok {
		defer c.Close()
	}
	if size > markup.MaxNotebook {
		return nil, problem(http.StatusBadRequest, "not_renderable", "The notebook is over 10 MiB, too large to render.")
	}
	src, err := io.ReadAll(io.LimitReader(body, markup.MaxNotebook+1))
	if err != nil {
		return nil, gitError(err)
	}
	dir := path.Dir(p.Path)
	if dir == "." {
		dir = ""
	}
	html, err := markup.Notebook(src, markup.Base{Owner: r.Owner, Repo: r.Name, Ref: ref, Dir: dir,
		Raw: mountFrom(ctx) + "/repos/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Name) + "/raw"})
	if errors.Is(err, markup.ErrNotNotebook) {
		return nil, problem(http.StatusBadRequest, "not_renderable", "The file isn't a Jupyter notebook in nbformat 4.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	etag, cache := etagFor(pin.Generation, fixed, "rendered", parts...)
	return api.GetRenderedFile200JSONResponse{Body: api.RenderedFile{Path: p.Path, CommitId: commit, Html: html},
		Headers: api.GetRenderedFile200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}
