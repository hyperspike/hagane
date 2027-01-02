// Package gitdb is Hagane's gitdb: server.Git on gitdb's public gRPC API,
// through github.com/hyperspike/gitdb/api. gitdb.git.v1 reads and writes
// repos; gitdb.admin.v1 creates and renames them and syncs users. One
// address, one credential.
//
// Hagane calls as its forge service account. On gitdb.git.v1 it also acts
// for the request's user (server.GitdbUser) through gitdb-acting-for, so
// gitdb's ref log and event stream name who wrote, and gitdb asks Hagane's
// AuthzProvider about that user rather than the service account. That
// needs act_as on the service account. Admin calls never act for anyone:
// gitdb refuses the header there. Repos are addressed by gitdb's int64 id,
// which renames and transfers keep. Hagane authorizes every request before
// it gets here, so gitdb's own refusals (PERMISSION_DENIED from a ref rule
// or for a user disabled in gitdb, FAILED_PRECONDITION on an archived repo)
// come back as problems with gitdb's message.
package gitdb

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/hyperspike/gitdb/api/client"
	adminv1 "github.com/hyperspike/gitdb/api/gen/gitdb/admin/v1"
	gitv1 "github.com/hyperspike/gitdb/api/gen/gitdb/git/v1"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/backup"
	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/signing"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Config says where gitdb is and how Hagane authenticates to it.
type Config struct {
	// Addr is the router's public gRPC address (host:port).
	Addr string
	// Token is the forge service account's credential. Creating users needs
	// a site admin, and creating and renaming repos an org admin.
	Token string
	// Insecure dials gRPC without TLS (tests, unix sockets).
	Insecure bool
	// CAFile is a PEM bundle the router's certificate chains to, in place
	// of the system roots: a private CA, such as forge-operator's.
	CAFile string
	// Results is the read-through cache for results fixed by commit ids;
	// nil for none.
	Results *cache.Results
}

// Git implements server.Git on gitdb.
type Git struct {
	c *client.Client
	// files is a comparison's file list, by its two commit ids, so that
	// paging a pull request's files lists them once.
	files *cache.Local[*gitv1.FileListResponse]
	// changes is each commit's changed paths, by gitdb repo and commit id:
	// a commit's diff with its parent never changes.
	changes *cache.Local[[]server.PathChange]

	// results is the read-through cache (nil: none).
	results *cache.Results

	forgeMu   sync.Mutex
	forgeKeys []signing.ForgeKey
	forgeAt   time.Time
}

var _ server.Git = (*Git)(nil)

// New dials gitdb lazily (the connection is made on the first call).
func New(cfg Config) (*Git, error) {
	// Spans for every call, carrying the trace to gitdb's router, and
	// every call counted and timed.
	opts := []client.Option{client.WithToken(cfg.Token),
		client.WithDialOptions(grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
			grpc.WithChainUnaryInterceptor(metrics.UnaryClient), grpc.WithChainStreamInterceptor(metrics.StreamClient))}
	switch {
	case cfg.Insecure:
		opts = append(opts, client.WithInsecure())
	case cfg.CAFile != "":
		tc, err := TLSConfig(cfg.CAFile)
		if err != nil {
			return nil, err
		}
		opts = append(opts, client.WithTLS(credentials.NewTLS(tc)))
	}
	c, err := client.New(cfg.Addr, opts...)
	if err != nil {
		return nil, err
	}
	return &Git{c: c, results: cfg.Results,
		files:   cache.NewLocal(cfg.Results, fileListKind, fileListsMax),
		changes: cache.NewLocal(cfg.Results, changesKind, changeCacheMax)}, nil
}

// Close closes the connection.
func (g *Git) Close() error { return g.c.Close() }

// TLSConfig trusts only the certificates in caFile, a PEM bundle: for
// gitdb's router, on gRPC and on smart HTTP, when a private CA signs it.
func TLSConfig(caFile string) (*tls.Config, error) {
	pem, err := os.ReadFile(caFile) // #nosec G304 -- the operator's gitdb CA file setting
	if err != nil {
		return nil, fmt.Errorf("gitdb CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("gitdb CA: %s has no PEM certificates", caFile)
	}
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}

// as is ctx for a gitdb.git.v1 call: acting for the request's gitdb user,
// if it has one.
func as(ctx context.Context) context.Context {
	if u := server.GitdbUser(ctx); u != "" {
		return client.ActingFor(ctx, u)
	}
	return ctx
}

func repoOf(k server.RepoKey) *gitv1.Repository {
	return &gitv1.Repository{Repo: &gitv1.Repository_Id{Id: k.GitdbID}}
}

func read(k server.RepoKey) *gitv1.ReadHeader { return &gitv1.ReadHeader{Repository: repoOf(k)} }

func write(k server.RepoKey) *gitv1.WriteHeader {
	return &gitv1.WriteHeader{Repository: repoOf(k), IdempotencyKey: uuid.NewString()}
}

func pin(h *gitv1.ResponseHeader) server.Pin { return server.Pin{Generation: h.GetGeneration()} }

// --- errors ---

// statusError maps a gitdb status onto a problem, or ErrRefConflict for a
// lost compare-and-set (ABORTED).
func statusError(err error) error {
	st, ok := status.FromError(err)
	if !ok {
		return err
	}
	p := func(code int, slug string) error {
		return &server.Problem{Status: code, Code: slug, Title: http.StatusText(code), Detail: st.Message()}
	}
	switch st.Code() {
	case codes.NotFound:
		return p(http.StatusNotFound, "not_found")
	case codes.InvalidArgument:
		return p(http.StatusBadRequest, "invalid_request")
	case codes.AlreadyExists:
		return p(http.StatusConflict, "exists")
	case codes.Aborted:
		return server.ErrRefConflict
	case codes.FailedPrecondition:
		return p(http.StatusConflict, "failed_precondition")
	case codes.PermissionDenied:
		return p(http.StatusForbidden, "gitdb_refused")
	case codes.ResourceExhausted:
		return p(http.StatusUnprocessableEntity, "too_large")
	case codes.Unavailable, codes.OutOfRange, codes.DeadlineExceeded:
		return p(http.StatusServiceUnavailable, "unavailable")
	}
	return fmt.Errorf("gitdb: %w", err)
}

// --- conversions ---

func text(b []byte) (s string, raw []byte) {
	if utf8.Valid(b) {
		return string(b), nil
	}
	return strings.ToValidUTF8(string(b), "\uFFFD"), b
}

func sig(s *gitv1.Signature) api.Signature {
	if s == nil {
		return api.Signature{}
	}
	name, _ := text(s.GetName())
	email, _ := text(s.GetEmail())
	return api.Signature{Name: name, Email: email, Date: s.GetWhen().AsTime()}
}

func commit(c *gitv1.Commit, body bool) api.GitCommit {
	if c == nil {
		return api.GitCommit{ParentIds: []string{}}
	}
	subject, _ := text(c.GetSubject())
	out := api.GitCommit{Id: c.GetId(), TreeId: c.GetTreeId(), ParentIds: append([]string{}, c.GetParentIds()...),
		Author: sig(c.GetAuthor()), Committer: sig(c.GetCommitter()), Subject: subject, Signed: c.GetSigned()}
	if body {
		out.Body, _ = text(c.GetBody())
	}
	return out
}

func commits(cs []*gitv1.Commit) []api.GitCommit {
	out := make([]api.GitCommit, 0, len(cs))
	for _, c := range cs {
		out = append(out, commit(c, false))
	}
	return out
}

var modes = map[gitv1.EntryMode]string{
	gitv1.EntryMode_ENTRY_MODE_FILE: "100644", gitv1.EntryMode_ENTRY_MODE_EXECUTABLE: "100755",
	gitv1.EntryMode_ENTRY_MODE_SYMLINK: "120000", gitv1.EntryMode_ENTRY_MODE_TREE: "040000",
	gitv1.EntryMode_ENTRY_MODE_SUBMODULE: "160000",
}

func entry(e *gitv1.TreeEntry, lastCommit string) api.TreeEntry {
	p, raw := text(e.GetPath())
	out := api.TreeEntry{Path: p, PathRaw: raw, Name: path.Base(p), Id: e.GetId(), Size: e.GetSize(),
		Mode: api.TreeEntryMode(modes[e.GetMode()]), LastCommitId: lastCommit, Type: "blob"}
	switch e.GetMode() {
	case gitv1.EntryMode_ENTRY_MODE_TREE:
		out.Type, out.Size = "tree", 0
	case gitv1.EntryMode_ENTRY_MODE_SYMLINK:
		out.Type = "symlink"
	case gitv1.EntryMode_ENTRY_MODE_SUBMODULE:
		out.Type, out.Size = "submodule", 0
	}
	return out
}

// content is a file's bytes as the API carries them: UTF-8 text as is,
// anything else base64.
func content(p []byte, info *gitv1.BlobInfo, data []byte, truncated bool) api.FileContent {
	ps, raw := text(p)
	out := api.FileContent{Path: ps, PathRaw: raw, Id: info.GetId(), Size: info.GetSize(), Truncated: truncated,
		Binary: info.GetBinary(), LfsPointer: info.GetLfsPointer(), Encoding: api.Utf8}
	if out.Binary || !utf8.Valid(data) {
		out.Encoding, out.Content = api.Base64, base64.StdEncoding.EncodeToString(data)
	} else {
		out.Content = string(data)
	}
	return out
}

var statuses = map[gitv1.FileStatus]string{
	gitv1.FileStatus_FILE_STATUS_ADDED: "added", gitv1.FileStatus_FILE_STATUS_DELETED: "deleted",
	gitv1.FileStatus_FILE_STATUS_MODIFIED: "modified", gitv1.FileStatus_FILE_STATUS_RENAMED: "renamed",
	gitv1.FileStatus_FILE_STATUS_COPIED: "copied", gitv1.FileStatus_FILE_STATUS_TYPE_CHANGED: "type_changed",
}

// paths are a change's path and, when it moved, its old one.
func paths(st gitv1.FileStatus, oldPath, newPath []byte) (p string, raw []byte, old string) {
	if st == gitv1.FileStatus_FILE_STATUS_DELETED {
		p, raw = text(oldPath)
		return p, raw, ""
	}
	p, raw = text(newPath)
	if st == gitv1.FileStatus_FILE_STATUS_RENAMED || st == gitv1.FileStatus_FILE_STATUS_COPIED {
		old, _ = text(oldPath)
	}
	return p, raw, old
}

func fileDiff(f *gitv1.FileDiff) api.FileDiff {
	p, raw, old := paths(f.GetStatus(), f.GetOldPath(), f.GetNewPath())
	patch, _ := text(f.GetPatch())
	return api.FileDiff{Path: p, PathRaw: raw, OldPath: old, Status: api.FileDiffStatus(statuses[f.GetStatus()]),
		Binary: f.GetBinary(), Additions: int(f.GetAdditions()), Deletions: int(f.GetDeletions()),
		Patch: patch, PatchTruncated: f.GetPatchTruncated()}
}

func fileStat(f *gitv1.FileStat) api.FileStat {
	p, raw, old := paths(f.GetStatus(), f.GetOldPath(), f.GetNewPath())
	return api.FileStat{Path: p, PathRaw: raw, OldPath: old, Status: api.FileStatStatus(statuses[f.GetStatus()]),
		Binary: f.GetBinary(), Additions: int(f.GetAdditions()), Deletions: int(f.GetDeletions())}
}

// --- reads ---

func (g *Git) TreeView(ctx context.Context, k server.RepoKey, ref, dir, token string, limit int, count bool) (api.TreeView, server.Pin, error) {
	call := func(ctx context.Context, rev string) (*gitv1.GetTreeViewResponse, error) {
		return g.c.View.GetTreeView(as(ctx), &gitv1.GetTreeViewRequest{Header: read(k), Revision: rev, Path: []byte(dir),
			Page: &gitv1.Page{Size: i32(limit), Token: token}, CountCommits: count})
	}
	var r *gitv1.GetTreeViewResponse
	id, pn, ok := g.commitOf(ctx, k, ref)
	var err error
	if ok {
		key := fmt.Sprintf("%d:%s:%x:%x:%d:%t", k.GitdbID, id, dir, token, limit, count)
		r, err = cache.Get(ctx, g.results, treeKind, key, func(ctx context.Context) (*gitv1.GetTreeViewResponse, error) { return call(ctx, id) })
	} else {
		r, err = call(ctx, ref)
	}
	if err != nil {
		return api.TreeView{}, server.Pin{}, statusError(err)
	}
	if !ok || pn == (server.Pin{}) {
		pn = pin(r.GetHeader())
	}
	view := api.TreeView{CommitId: r.GetCommit().GetId(), Commit: commit(r.GetCommit(), false), TreeId: r.GetTreeId(),
		Path: dir, PathCommitId: r.GetPathCommitId(), TotalEntries: int(r.GetTotalEntries()),
		Commits: commits(r.GetCommits()), LastCommitsTruncated: r.GetLastCommitsTruncated(),
		CommitCount: r.GetCommitCount(), CommitCountTruncated: r.GetCommitCountTruncated(),
		NextCursor: r.GetNextPageToken(), Entries: make([]api.TreeEntry, 0, len(r.GetEntries()))}
	for _, e := range r.GetEntries() {
		view.Entries = append(view.Entries, entry(e.GetEntry(), e.GetLastCommitId()))
	}
	if rd := r.GetReadme(); rd != nil {
		view.Readme = content(rd.GetPath(), rd.GetInfo(), rd.GetData(), rd.GetTruncated())
	}
	return view, pn, nil
}

// blobLimit is the blob page's cap, as the spike set it.
const blobLimit = 1 << 20

func (g *Git) BlobView(ctx context.Context, k server.RepoKey, ref, p string) (api.BlobView, server.Pin, error) {
	r, err := g.c.View.GetBlobView(as(ctx), &gitv1.GetBlobViewRequest{Header: read(k), Revision: ref, Path: []byte(p), Limit: blobLimit})
	if err != nil {
		return api.BlobView{}, server.Pin{}, statusError(err)
	}
	view := api.BlobView{CommitId: r.GetCommitId(), File: content([]byte(p), r.GetInfo(), r.GetData(), r.GetTruncated()),
		Language: r.GetLanguage(), Lines: int(r.GetLines()), Mode: api.BlobViewMode(modes[r.GetInfo().GetMode()])}
	if lc := r.GetLastCommit(); lc != nil {
		view.LastCommit = commit(lc, false)
	}
	return view, pin(r.GetHeader()), nil
}

// Grep is TreeService.Grep, its stream read whole.
func (g *Git) Grep(ctx context.Context, k server.RepoKey, revision string, q server.GrepQuery) (server.GrepResult, error) {
	req := &gitv1.GrepRequest{Header: read(k), Revision: revision, Pattern: []byte(q.Pattern), FixedStrings: q.Fixed,
		IgnoreCase: q.IgnoreCase, MaxMatches: i32(q.Max)}
	for _, p := range q.Paths {
		// gitdb takes a directory without its trailing slash.
		if p = strings.Trim(p, "/"); p != "" {
			req.Paths = append(req.Paths, []byte(p))
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := g.c.Tree.Grep(as(ctx), req)
	if err != nil {
		return server.GrepResult{}, statusError(err)
	}
	var out server.GrepResult
	for {
		m, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return server.GrepResult{}, statusError(err)
		}
		for _, x := range m.GetMatches() {
			out.Matches = append(out.Matches, server.GrepLine{Path: string(x.GetPath()), Line: int(x.GetLineNumber()), Text: string(x.GetLine())})
		}
		out.Truncated = out.Truncated || m.GetTruncated()
	}
}

// RawBlob streams a file's whole content. The first message is read before
// returning, so a missing path is an error here and not a broken body.
func (g *Git) RawBlob(ctx context.Context, k server.RepoKey, ref, p string) (io.Reader, int64, server.Pin, error) {
	ctx, cancel := context.WithCancel(ctx)
	stream, err := g.c.Blob.GetBlob(as(ctx), &gitv1.GetBlobRequest{Header: read(k), Revision: ref, Path: []byte(p)})
	if err != nil {
		cancel()
		return nil, 0, server.Pin{}, statusError(err)
	}
	first, err := stream.Recv()
	if err != nil {
		cancel()
		if errors.Is(err, io.EOF) {
			return nil, 0, server.Pin{}, &server.Problem{Status: 404, Code: "not_found", Title: "Not Found", Detail: "No such file."}
		}
		return nil, 0, server.Pin{}, statusError(err)
	}
	pr, pw := io.Pipe()
	go func() {
		defer cancel()
		if _, err := pw.Write(first.GetData()); err != nil {
			return
		}
		for {
			m, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				_ = pw.Close()
				return
			}
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			if _, err := pw.Write(m.GetData()); err != nil {
				return
			}
		}
	}()
	return pr, first.GetInfo().GetSize(), pin(first.GetHeader()), nil
}

// Archive streams revision's tree as a tar archive. The first message,
// which names the commit, is read before returning.
func (g *Git) Archive(ctx context.Context, k server.RepoKey, revision string) (io.ReadCloser, string, error) {
	return g.archive(ctx, k, revision, gitv1.ArchiveFormat_ARCHIVE_FORMAT_TAR, "")
}

// SourceArchive streams revision's files in format, each path after prefix.
func (g *Git) SourceArchive(ctx context.Context, k server.RepoKey, revision string, format server.ArchiveFormat, prefix string) (io.ReadCloser, error) {
	f := gitv1.ArchiveFormat_ARCHIVE_FORMAT_TAR_GZ
	if format == server.ArchiveZip {
		f = gitv1.ArchiveFormat_ARCHIVE_FORMAT_ZIP
	}
	rc, _, err := g.archive(ctx, k, revision, f, prefix)
	return rc, err
}

func (g *Git) archive(ctx context.Context, k server.RepoKey, revision string, format gitv1.ArchiveFormat, prefix string) (io.ReadCloser, string, error) {
	ctx, cancel := context.WithCancel(ctx)
	stream, err := g.c.Archive.GetArchive(as(ctx), &gitv1.GetArchiveRequest{Header: read(k), Revision: revision,
		Format: format, Prefix: prefix})
	if err != nil {
		cancel()
		return nil, "", statusError(err)
	}
	first, err := stream.Recv()
	if err != nil {
		cancel()
		if errors.Is(err, io.EOF) {
			return nil, "", &server.Problem{Status: 404, Code: "not_found", Title: "Not Found", Detail: "No such revision."}
		}
		return nil, "", statusError(err)
	}
	pr, pw := io.Pipe()
	go func() {
		defer cancel()
		if _, err := pw.Write(first.GetData()); err != nil {
			return
		}
		for {
			m, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				_ = pw.Close()
				return
			}
			if err != nil {
				_ = pw.CloseWithError(statusError(err))
				return
			}
			if _, err := pw.Write(m.GetData()); err != nil {
				return
			}
		}
	}()
	return archiveReader{pr, cancel}, first.GetCommitId(), nil
}

// Bundle streams a git bundle of the repo's branches and tags, for an org
// export; a repo with none is (nil, nil). The first message, which lists
// the refs, is read before returning.
func (g *Git) Bundle(ctx context.Context, _ string, gitdbID int64) (io.ReadCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	stream, err := g.c.Archive.GetBundle(as(ctx), &gitv1.GetBundleRequest{Header: read(server.RepoKey{GitdbID: gitdbID})})
	if err != nil {
		cancel()
		return nil, statusError(err)
	}
	first, err := stream.Recv()
	if errors.Is(err, io.EOF) || (err == nil && len(first.GetRefs()) == 0 && len(first.GetData()) == 0) {
		cancel()
		return nil, nil
	}
	if err != nil {
		cancel()
		return nil, statusError(err)
	}
	pr, pw := io.Pipe()
	go func() {
		defer cancel()
		if _, err := pw.Write(first.GetData()); err != nil {
			return
		}
		for {
			m, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				_ = pw.Close()
				return
			}
			if err != nil {
				_ = pw.CloseWithError(statusError(err))
				return
			}
			if _, err := pw.Write(m.GetData()); err != nil {
				return
			}
		}
	}()
	return archiveReader{pr, cancel}, nil
}

// archiveReader is an archive's stream; closing it ends the RPC.
type archiveReader struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (a archiveReader) Close() error {
	a.cancel()
	return a.PipeReader.Close()
}

func (g *Git) CommitView(ctx context.Context, k server.RepoKey, id string) (api.CommitView, server.Pin, error) {
	var (
		c     *gitv1.GetCommitResponse
		view  = api.CommitView{Files: []api.FileDiff{}}
		eg, _ = errgroup.WithContext(ctx)
	)
	eg.Go(func() (err error) {
		c, err = g.c.Commit.GetCommit(as(ctx), &gitv1.GetCommitRequest{Header: read(k), Revision: id})
		return err
	})
	eg.Go(func() error {
		stream, err := g.c.Diff.CommitDiff(as(ctx), &gitv1.CommitDiffRequest{Header: read(k), Revision: id})
		if err != nil {
			return err
		}
		for {
			m, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			for _, f := range m.GetFiles() {
				view.Files = append(view.Files, fileDiff(f))
			}
			view.FilesTruncated = view.FilesTruncated || m.GetFilesTruncated()
		}
	})
	if err := eg.Wait(); err != nil {
		return api.CommitView{}, server.Pin{}, statusError(err)
	}
	view.Commit = commit(c.GetCommit(), true)
	return view, pin(c.GetHeader()), nil
}

func (g *Git) CompareView(ctx context.Context, k server.RepoKey, base, head string, threeDot, mergeable bool) (api.CompareView, server.Pin, error) {
	r, err := g.compareView(ctx, k, base, head, threeDot, mergeable)
	if err != nil {
		return api.CompareView{}, server.Pin{}, statusError(err)
	}
	view := api.CompareView{BaseId: r.GetBaseId(), HeadId: r.GetHeadId(), MergeBaseId: r.GetMergeBaseId(),
		Ahead: int(r.GetAhead()), Behind: int(r.GetBehind()), Commits: commits(r.GetCommits()),
		CommitsTruncated: r.GetCommitsTruncated(), Additions: r.GetAdditions(), Deletions: r.GetDeletions(),
		Files: make([]api.FileStat, 0, len(r.GetFiles())), DiffBaseId: r.GetBaseId()}
	if threeDot {
		view.DiffBaseId = r.GetMergeBaseId()
	}
	for _, f := range r.GetFiles() {
		view.Files = append(view.Files, fileStat(f))
	}
	if m := r.GetMergeable(); mergeable && m != nil {
		view.Mergeable = api.MergeStatus{Mergeable: m.GetMergeable(), ConflictedPaths: int(m.GetConflictedPaths())}
	}
	return view, pin(r.GetHeader()), nil
}

// compareKind is gitdb's answer to a comparison of two commit ids, which
// it fixes for good, mergeability included (docs/design/caching.md §2).
var compareKind = cache.Proto("compare", 1, 24*time.Hour, func() *gitv1.GetCompareViewResponse { return &gitv1.GetCompareViewResponse{} })

// commitID is a full commit id, as server.immutable takes it.
var commitID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// compareView is gitdb's comparison of base and head, through the results
// cache when both are commit ids. A hit doesn't ask gitdb, so gitdb's own
// check of the acting user is skipped: Hagane has authorized the repo
// before any of its reads, gitdb grants reads by repo and not by ref, and
// the key is the repo's gitdb id, which is never reused. The response's
// generation is the first read's, which immutable reads don't use.
func (g *Git) compareView(ctx context.Context, k server.RepoKey, base, head string, threeDot, mergeable bool) (*gitv1.GetCompareViewResponse, error) {
	call := func(ctx context.Context) (*gitv1.GetCompareViewResponse, error) {
		return g.c.View.GetCompareView(as(ctx), &gitv1.GetCompareViewRequest{Header: read(k), Base: base, Head: head,
			MergeBase: threeDot, CheckMergeable: mergeable})
	}
	if !commitID.MatchString(base) || !commitID.MatchString(head) {
		return call(ctx)
	}
	key := fmt.Sprintf("%d:%s:%s:%t:%t", k.GitdbID, base, head, threeDot, mergeable)
	return cache.Get(ctx, g.results, compareKind, key, call)
}

// The results cached by commit ids (docs/design/caching.md §2), each for
// a day, since nothing but eviction ends them.
var (
	treeKind     = cache.Proto("tree", 1, 24*time.Hour, func() *gitv1.GetTreeViewResponse { return &gitv1.GetTreeViewResponse{} })
	blameKind    = cache.JSON[api.BlameView]("blame", 1, 24*time.Hour)
	languageKind = cache.JSON[[]server.Language]("languages", 1, 24*time.Hour)
	fileListKind = cache.Proto("file-list", 1, 24*time.Hour, func() *gitv1.FileListResponse { return &gitv1.FileListResponse{} })
	changesKind  = cache.JSON[[]server.PathChange]("changes", 1, 24*time.Hour)
)

// How many of each this process keeps itself.
const (
	fileListsMax = 1024
	// changeCacheMax: a build lists at most 2000 commits (History twice),
	// so this keeps about fifty repos' worth.
	changeCacheMax = 100_000
)

// commitOf is the commit ref names, for a read cached by commit id, and
// the repo's generation now when ref is a branch or tag, for its ETag (a
// cached answer's is when it was stored). ok is false, and the caller
// reads by ref uncached, without a results cache (no extra call is made
// then), for an empty ref, or when gitdb can't resolve it, so that errors
// are the read's own.
func (g *Git) commitOf(ctx context.Context, k server.RepoKey, ref string) (string, server.Pin, bool) {
	if commitID.MatchString(ref) {
		return ref, server.Pin{}, true
	}
	if ref == "" || g.results == nil {
		return "", server.Pin{}, false
	}
	r, err := g.c.Commit.GetCommit(as(ctx), &gitv1.GetCommitRequest{Header: read(k), Revision: ref})
	if err != nil || !commitID.MatchString(r.GetCommit().GetId()) {
		return "", server.Pin{}, false
	}
	return r.GetCommit().GetId(), pin(r.GetHeader()), true
}

// CompareFiles is one page of a comparison's patches: the file list (cached
// by the two ids), then CompareDiff limited to the page's paths.
func (g *Git) CompareFiles(ctx context.Context, k server.RepoKey, baseID, headID string, offset, limit int) ([]api.FileDiff, int, server.Pin, error) {
	listFiles := func(ctx context.Context) (*gitv1.FileListResponse, error) {
		return g.c.Diff.FileList(as(ctx), &gitv1.FileListRequest{Header: read(k), Base: baseID, Head: headID})
	}
	var fl *gitv1.FileListResponse
	var err error
	if commitID.MatchString(baseID) && commitID.MatchString(headID) {
		fl, err = g.files.Get(ctx, fmt.Sprintf("%d:%s:%s", k.GitdbID, baseID, headID), listFiles)
	} else {
		fl, err = listFiles(ctx)
	}
	if err != nil {
		return nil, 0, server.Pin{}, statusError(err)
	}
	list := fl.GetFiles()
	page := list[min(offset, len(list)):min(offset+limit, len(list))]
	out := make([]api.FileDiff, 0, len(page))
	if len(page) == 0 {
		return out, len(list), server.Pin{}, nil
	}
	opts := &gitv1.DiffOptions{}
	for _, f := range page {
		opts.Paths = append(opts.Paths, f.GetNewPath())
		if f.GetStatus() == gitv1.FileStatus_FILE_STATUS_DELETED || len(f.GetNewPath()) == 0 {
			opts.Paths[len(opts.Paths)-1] = f.GetOldPath()
		}
	}
	stream, err := g.c.Diff.CompareDiff(as(ctx), &gitv1.CompareDiffRequest{Header: read(k), Base: baseID, Head: headID, Options: opts})
	if err != nil {
		return nil, 0, server.Pin{}, statusError(err)
	}
	var p server.Pin
	for {
		m, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, server.Pin{}, statusError(err)
		}
		if m.GetHeader() != nil {
			p = pin(m.GetHeader())
		}
		for _, f := range m.GetFiles() {
			out = append(out, fileDiff(f))
		}
	}
	return out, len(list), p, nil
}

func (g *Git) Blame(ctx context.Context, k server.RepoKey, ref, p string, from, to int) (api.BlameView, server.Pin, error) {
	id, pn, ok := g.commitOf(ctx, k, ref)
	if !ok {
		return g.blame(ctx, k, ref, p, from, to, "")
	}
	key := fmt.Sprintf("%d:%s:%x:%d:%d", k.GitdbID, id, p, from, to)
	view, err := cache.Get(ctx, g.results, blameKind, key, func(ctx context.Context) (api.BlameView, error) {
		v, _, err := g.blame(ctx, k, id, p, from, to, id)
		return v, err
	})
	if err != nil {
		return api.BlameView{}, server.Pin{}, err
	}
	// pn is the repo's generation for a branch; a read by commit id, whose
	// ETag doesn't use it, has none.
	return view, pn, nil
}

// blame is gitdb's blame of p at ref; id is ref's commit, or "" for blame
// to resolve.
func (g *Git) blame(ctx context.Context, k server.RepoKey, ref, p string, from, to int, id string) (api.BlameView, server.Pin, error) {
	stream, err := g.c.Blame.Blame(as(ctx), &gitv1.BlameRequest{Header: read(k), Revision: ref, Path: []byte(p),
		FirstLine: i32(from), LastLine: i32(to)})
	if err != nil {
		return api.BlameView{}, server.Pin{}, statusError(err)
	}
	view := api.BlameView{Path: p, Ranges: []api.BlameRange{}, Commits: []api.GitCommit{}}
	var pn server.Pin
	for {
		m, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return api.BlameView{}, server.Pin{}, statusError(err)
		}
		if m.GetHeader() != nil {
			pn = pin(m.GetHeader())
		}
		for _, r := range m.GetRanges() {
			orig, _ := text(r.GetOrigPath())
			br := api.BlameRange{CommitId: r.GetCommitId(), FirstLine: int(r.GetFirstLine()), Count: int(r.GetCount()),
				OrigFirstLine: int(r.GetOrigFirstLine()), Lines: make([]string, 0, len(r.GetLines()))}
			if orig != p {
				br.OrigPath = orig
			}
			for _, l := range r.GetLines() {
				s, _ := text(l)
				br.Lines = append(br.Lines, s)
			}
			view.Ranges = append(view.Ranges, br)
		}
		view.Commits = append(view.Commits, commits(m.GetCommits())...)
		view.Truncated = view.Truncated || m.GetTruncated()
	}
	// Blame names the revision it read in no field of its own; the first
	// range's commit is not it. Resolve it, cheaply, unless it is known.
	if id == "" {
		c, err := g.c.Commit.GetCommit(as(ctx), &gitv1.GetCommitRequest{Header: read(k), Revision: ref})
		if err != nil {
			return api.BlameView{}, server.Pin{}, statusError(err)
		}
		id = c.GetCommit().GetId()
	}
	view.CommitId = id
	return view, pn, nil
}

// Generation is the repo's generation, from the cheapest read. The ref
// event stream will keep it in PostgreSQL instead (no gitdb call).
func (g *Git) Generation(ctx context.Context, k server.RepoKey) (int64, error) {
	r, err := g.c.Repository.Exists(as(ctx), &gitv1.ExistsRequest{Header: read(k)})
	if err != nil {
		return 0, statusError(err)
	}
	return r.GetHeader().GetGeneration(), nil
}

func (g *Git) Languages(ctx context.Context, k server.RepoKey, revision string) ([]server.Language, error) {
	id, _, ok := g.commitOf(ctx, k, revision)
	if !ok {
		return g.languages(ctx, k, revision)
	}
	return cache.Get(ctx, g.results, languageKind, fmt.Sprintf("%d:%s", k.GitdbID, id), func(ctx context.Context) ([]server.Language, error) {
		return g.languages(ctx, k, id)
	})
}

// languages is gitdb's language stats at revision.
func (g *Git) languages(ctx context.Context, k server.RepoKey, revision string) ([]server.Language, error) {
	r, err := g.c.Repository.Languages(as(ctx), &gitv1.LanguagesRequest{Header: read(k), Revision: revision})
	if err != nil {
		return nil, statusError(err)
	}
	out := make([]server.Language, 0, len(r.GetLanguages()))
	for _, l := range r.GetLanguages() {
		out = append(out, server.Language{Name: l.GetName(), Bytes: l.GetBytes(), Share: l.GetShare()})
	}
	return out, nil
}

// --- refs ---

const (
	heads = "refs/heads/"
	tags  = "refs/tags/"
)

func (g *Git) ListBranches(ctx context.Context, k server.RepoKey, token string, limit int) ([]server.Ref, string, error) {
	r, err := g.c.Ref.ListRefs(as(ctx), &gitv1.ListRefsRequest{Header: read(k), Prefixes: []string{heads},
		Page: &gitv1.Page{Size: i32(limit), Token: token}})
	if err != nil {
		return nil, "", statusError(err)
	}
	out := make([]server.Ref, 0, len(r.GetRefs()))
	for _, ref := range r.GetRefs() {
		out = append(out, server.Ref{Name: strings.TrimPrefix(ref.GetName(), heads), Commit: ref.GetTarget()})
	}
	return out, r.GetNextPageToken(), nil
}

func (g *Git) ListTags(ctx context.Context, k server.RepoKey, order, token string, limit int) ([]server.Tag, string, error) {
	r, err := g.c.Commit.ListTags(as(ctx), &gitv1.ListTagsRequest{Header: read(k), Order: order,
		Page: &gitv1.Page{Size: i32(limit), Token: token}})
	if err != nil {
		return nil, "", statusError(err)
	}
	out := make([]server.Tag, 0, len(r.GetTags()))
	for _, t := range r.GetTags() {
		tag := server.Tag{Name: strings.TrimPrefix(t.GetName(), tags), Target: t.GetId(), Annotated: t.GetAnnotated(),
			Created: t.GetCreated().AsTime()}
		if t.GetTargetType() == gitv1.ObjectType_OBJECT_TYPE_COMMIT {
			tag.CommitID = t.GetTargetId()
		}
		out = append(out, tag)
	}
	return out, r.GetNextPageToken(), nil
}

func (g *Git) ListCommits(ctx context.Context, k server.RepoKey, ref, path, token string, limit int) ([]api.GitCommit, string, server.Pin, error) {
	f := &gitv1.CommitFilter{Revision: ref}
	if path != "" {
		f.Paths = [][]byte{[]byte(path)}
	}
	r, err := g.c.Commit.ListCommits(as(ctx), &gitv1.ListCommitsRequest{Header: read(k), Filter: f,
		Page: &gitv1.Page{Size: i32(limit), Token: token}})
	if err != nil {
		return nil, "", server.Pin{}, statusError(err)
	}
	return commits(r.GetCommits()), r.GetNextPageToken(), pin(r.GetHeader()), nil
}

func (g *Git) CommitsSince(ctx context.Context, k server.RepoKey, commit string, after time.Time, token string, limit int) ([]api.GitCommit, string, error) {
	r, err := g.c.Commit.ListCommits(as(ctx), &gitv1.ListCommitsRequest{Header: read(k),
		Filter: &gitv1.CommitFilter{Revision: commit, After: timestamppb.New(after), NoMerges: true},
		Page:   &gitv1.Page{Size: i32(limit), Token: token}})
	if err != nil {
		return nil, "", statusError(err)
	}
	return commits(r.GetCommits()), r.GetNextPageToken(), nil
}

func (g *Git) Branch(ctx context.Context, k server.RepoKey, name string) (string, bool, error) {
	r, err := g.c.Ref.FindBranch(as(ctx), &gitv1.FindBranchRequest{Header: read(k), Name: heads + name})
	if status.Code(err) == codes.NotFound {
		// A missing branch, or a missing repo: the caller has already
		// resolved the repo, so it is the branch.
		return "", false, nil
	}
	if err != nil {
		return "", false, statusError(err)
	}
	return r.GetRef().GetTarget(), true, nil
}

// ResolveCommit is the commit revision names, if any.
func (g *Git) ResolveCommit(ctx context.Context, k server.RepoKey, revision string) (string, bool, error) {
	c, err := g.c.Commit.GetCommit(as(ctx), &gitv1.GetCommitRequest{Header: read(k), Revision: revision})
	switch status.Code(err) {
	case codes.OK:
		return c.GetCommit().GetId(), true, nil
	case codes.NotFound:
		return "", false, nil
	}
	return "", false, statusError(err)
}

func (g *Git) Ref(ctx context.Context, k server.RepoKey, full string) (string, bool, error) {
	r, err := g.c.Ref.ListRefs(as(ctx), &gitv1.ListRefsRequest{Header: read(k), Prefixes: []string{full}})
	if err != nil {
		return "", false, statusError(err)
	}
	for _, ref := range r.GetRefs() {
		if ref.GetName() == full {
			return ref.GetTarget(), true, nil
		}
	}
	return "", false, nil
}

func (g *Git) UpdateRefs(ctx context.Context, k server.RepoKey, updates ...server.RefUpdate) error {
	req := &gitv1.UpdateRefsRequest{Header: write(k)}
	for _, u := range updates {
		name := heads + u.Name
		if u.Full {
			name = u.Name
		}
		c := &gitv1.RefChange{Name: name, OldTarget: u.Old, NewTarget: u.New}
		if u.Source != nil {
			c.SourceRepositoryId = u.Source.GitdbID
		}
		req.Changes = append(req.Changes, c)
	}
	_, err := g.c.Ref.UpdateRefs(as(ctx), req)
	if err != nil {
		return statusError(err)
	}
	return nil
}

var mergeMethods = map[string]gitv1.MergeMethod{"merge": gitv1.MergeMethod_MERGE_METHOD_MERGE,
	"squash": gitv1.MergeMethod_MERGE_METHOD_SQUASH, "rebase": gitv1.MergeMethod_MERGE_METHOD_REBASE,
	"fast_forward": gitv1.MergeMethod_MERGE_METHOD_FAST_FORWARD, "rebase_onto_source": gitv1.MergeMethod_MERGE_METHOD_REBASE_ONTO_SOURCE}

func (g *Git) Merge(ctx context.Context, k server.RepoKey, m server.Merge) (string, error) {
	method, ok := mergeMethods[m.Method]
	if !ok {
		return "", fmt.Errorf("gitdb: no merge method %q", m.Method)
	}
	who := &gitv1.Signature{Name: []byte(m.Author.Name), Email: []byte(m.Author.Email),
		When: timestamppb.New(m.Author.Date), Timezone: "+0000"}
	req := &gitv1.MergeBranchRequest{Header: write(k), TargetBranch: heads + m.Target,
		ExpectedTarget: m.ExpectedTarget, Source: m.Source, Method: method, Author: who, Committer: who, Message: []byte(m.Message)}
	if m.SourceRepo != nil {
		req.SourceRepositoryId = m.SourceRepo.GitdbID
	}
	req.Upstream = m.Upstream
	r, err := g.c.Operation.MergeBranch(as(ctx), req)
	if st, ok := status.FromError(err); ok && st.Code() == codes.FailedPrecondition {
		// A conflict carries its paths; a refused fast-forward, none.
		c := &server.MergeConflict{}
		for _, d := range st.Details() {
			if l, ok := d.(*gitv1.ListConflictsResponse); ok {
				for _, x := range l.GetConflicts() {
					c.Paths = append(c.Paths, string(x.GetPath()))
				}
			}
		}
		return "", c
	}
	if err != nil {
		return "", statusError(err)
	}
	return r.GetCommitId(), nil
}

// SpeculativeMerge builds a merge-queue batch.
func (g *Git) SpeculativeMerge(ctx context.Context, k server.RepoKey, target, expected string, entries []server.SpecEntry) ([]server.SpecResult, error) {
	req := &gitv1.SpeculativeMergeRequest{Header: write(k), TargetBranch: heads + target, ExpectedTarget: expected}
	var committer *gitv1.Signature
	for _, e := range entries {
		method, ok := mergeMethods[e.Method]
		if !ok {
			return nil, fmt.Errorf("gitdb: no merge method %q", e.Method)
		}
		who := &gitv1.Signature{Name: []byte(e.Author.Name), Email: []byte(e.Author.Email),
			When: timestamppb.New(e.Author.Date), Timezone: "+0000"}
		if committer == nil {
			committer = who
		}
		req.Entries = append(req.Entries, &gitv1.SpeculativeEntry{Source: e.Source, Method: method, Author: who,
			Message: []byte(e.Message), Ref: e.Ref})
	}
	req.Committer = committer
	r, err := g.c.Operation.SpeculativeMerge(as(ctx), req)
	if status.Code(err) == codes.Aborted {
		return nil, server.ErrRefConflict
	}
	if err != nil {
		return nil, statusError(err)
	}
	out := make([]server.SpecResult, len(r.GetResults()))
	for i, x := range r.GetResults() {
		reason := x.GetReason()
		if len(x.GetConflicts()) > 0 && reason == "" {
			reason = "conflicts"
		}
		out[i] = server.SpecResult{Commit: x.GetCommitId(), Skipped: x.GetSkipped(), Reason: reason, UpToDate: x.GetUpToDate()}
	}
	return out, nil
}

// CommitFiles writes c's files, in path order, as one commit.
func (g *Git) CommitFiles(ctx context.Context, k server.RepoKey, c server.Commit) (string, error) {
	stream, err := g.c.Operation.CommitFiles(as(ctx))
	if err != nil {
		return "", statusError(err)
	}
	paths := make([]string, 0, len(c.Files))
	for p := range c.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var acts []*gitv1.FileAction
	var contents [][]byte
	for _, p := range paths {
		acts = append(acts, &gitv1.FileAction{Kind: gitv1.FileAction_KIND_UPDATE, Path: []byte(p)})
		contents = append(contents, []byte(c.Files[p]))
	}
	for _, ch := range c.Changes {
		a := &gitv1.FileAction{Kind: changeKinds[ch.Kind], Path: []byte(ch.Path), Executable: ch.Executable}
		switch ch.Kind {
		case "create", "update":
			contents = append(contents, ch.Content)
		case "move":
			a.PreviousPath = []byte(ch.From)
		}
		acts = append(acts, a)
	}
	who := &gitv1.Signature{Name: []byte(c.Author.Name), Email: []byte(c.Author.Email),
		When: timestamppb.New(c.Author.Date), Timezone: "+0000"}
	if err := stream.Send(&gitv1.CommitFilesRequest{Msg: &gitv1.CommitFilesRequest_Header{Header: &gitv1.CommitFilesHeader{
		Header: write(k), Branch: heads + c.Branch, ExpectedTarget: c.ExpectedTarget, StartPoint: c.StartPoint, Author: who, Committer: who,
		Message: []byte(c.Message), Actions: acts}}}); err != nil {
		return "", statusError(err)
	}
	for _, b := range contents {
		for last := false; !last; {
			n := min(len(b), contentChunk)
			last = n == len(b)
			if err := stream.Send(&gitv1.CommitFilesRequest{Msg: &gitv1.CommitFilesRequest_Content{Content: &gitv1.FileContent{
				Data: b[:n], Last: last}}}); err != nil {
				// The stream's own error says why it ended.
				if _, rerr := stream.CloseAndRecv(); rerr != nil {
					err = rerr
				}
				return "", statusError(err)
			}
			b = b[n:]
		}
	}
	r, err := stream.CloseAndRecv()
	if err != nil {
		return "", statusError(err)
	}
	return r.GetCommitId(), nil
}

// contentChunk is the most of a file sent in one message.
const contentChunk = 1 << 20

var changeKinds = map[string]gitv1.FileAction_Kind{"create": gitv1.FileAction_KIND_CREATE, "update": gitv1.FileAction_KIND_UPDATE,
	"delete": gitv1.FileAction_KIND_DELETE, "move": gitv1.FileAction_KIND_MOVE}

var conflictTypes = map[gitv1.Conflict_Type]string{
	gitv1.Conflict_TYPE_CONTENT: "content", gitv1.Conflict_TYPE_MODIFY_DELETE: "modify_delete",
	gitv1.Conflict_TYPE_ADD_ADD: "add_add", gitv1.Conflict_TYPE_RENAME: "rename",
	gitv1.Conflict_TYPE_FILE_DIRECTORY: "file_directory", gitv1.Conflict_TYPE_BINARY: "binary",
}

// IsAncestor says whether ancestor is descendant or one of its ancestors,
// in the repo with gitdb id repo: for the policy hook (authz.History).
func (g *Git) IsAncestor(ctx context.Context, repo int64, ancestor, descendant string) (bool, error) {
	r, err := g.c.Commit.IsAncestor(ctx, &gitv1.IsAncestorRequest{Header: read(server.RepoKey{GitdbID: repo}),
		Ancestor: ancestor, Descendant: descendant})
	if err != nil {
		return false, statusError(err)
	}
	return r.GetAncestor(), nil
}

// BranchTip is a branch's commit, by the repo's gitdb id (authz.History).
func (g *Git) BranchTip(ctx context.Context, repo int64, branch string) (string, bool, error) {
	return g.Branch(ctx, server.RepoKey{GitdbID: repo}, branch)
}

// CommitSignatures reads signed commits' signatures and payloads.
func (g *Git) CommitSignatures(ctx context.Context, k server.RepoKey, ids []string) (map[string]server.SignedPayload, error) {
	out := map[string]server.SignedPayload{}
	if len(ids) == 0 {
		return out, nil
	}
	r, err := g.c.Commit.GetCommits(as(ctx), &gitv1.GetCommitsRequest{Header: read(k), Revisions: ids, IncludeSignature: true})
	if err != nil {
		return nil, statusError(err)
	}
	for _, c := range r.GetCommits() {
		if len(c.GetSignature()) > 0 {
			out[c.GetId()] = server.SignedPayload{Signature: c.GetSignature(), Payload: c.GetSignedPayload()}
		}
	}
	return out, nil
}

// CommitMessages reads commits' whole messages.
func (g *Git) CommitMessages(ctx context.Context, k server.RepoKey, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	r, err := g.c.Commit.GetCommits(as(ctx), &gitv1.GetCommitsRequest{Header: read(k), Revisions: ids})
	if err != nil {
		return nil, statusError(err)
	}
	out := make([]string, 0, len(r.GetCommits()))
	for _, c := range r.GetCommits() {
		out = append(out, commit(c, true).Body)
	}
	return out, nil
}

// forgeKeysTTL is how long gitdb's signing keys are kept: a rotation adds a
// version, and every older one stays listed, so a stale list only misses
// the newest key for a while.
const forgeKeysTTL = 5 * time.Minute

// ForgeKeys lists gitdb's signing keys, cached for forgeKeysTTL.
func (g *Git) ForgeKeys(ctx context.Context) ([]signing.ForgeKey, error) {
	g.forgeMu.Lock()
	defer g.forgeMu.Unlock()
	if g.forgeKeys != nil && time.Since(g.forgeAt) < forgeKeysTTL {
		return g.forgeKeys, nil
	}
	r, err := g.c.Admin.ListSigningKeys(ctx, &adminv1.ListSigningKeysRequest{})
	if err != nil {
		return nil, statusError(err)
	}
	keys := make([]signing.ForgeKey, 0, len(r.GetKeys()))
	for _, k := range r.GetKeys() {
		keys = append(keys, signing.ForgeKey{PublicKey: k.GetPublicKey(), Created: k.GetCreated().AsTime(),
			OpenPGPFingerprint: k.GetOpenpgpFingerprint(), OpenPGPPublicKey: k.GetOpenpgpPublicKey(), Org: k.GetOrgId()})
	}
	g.forgeKeys, g.forgeAt = keys, time.Now()
	return keys, nil
}

// ListConflicts lists how merging source into target conflicts.
func (g *Git) ListConflicts(ctx context.Context, k server.RepoKey, target, source string) ([]server.Conflict, error) {
	r, err := g.c.Conflict.ListConflicts(as(ctx), &gitv1.ListConflictsRequest{Header: read(k), Target: target, Source: source,
		IncludeMerged: true})
	if err != nil {
		return nil, statusError(err)
	}
	out := make([]server.Conflict, 0, len(r.GetConflicts()))
	for _, c := range r.GetConflicts() {
		typ, ok := conflictTypes[c.GetType()]
		if !ok {
			typ = "other"
		}
		out = append(out, server.Conflict{Path: string(c.GetPath()), Type: typ, Message: string(c.GetMessage()),
			Merged: string(c.GetMerged()), TooLarge: c.GetMergedTooLarge()})
	}
	return out, nil
}

// ResolveConflicts writes a conflicted merge with the caller's contents.
func (g *Git) ResolveConflicts(ctx context.Context, k server.RepoKey, res server.Resolve) (string, error) {
	stream, err := g.c.Operation.ResolveConflicts(as(ctx))
	if err != nil {
		return "", statusError(err)
	}
	paths := make([]string, 0, len(res.Files))
	for p := range res.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	rs := make([]*gitv1.Resolution, len(paths))
	for i, p := range paths {
		rs[i] = &gitv1.Resolution{Path: []byte(p), Delete: res.Files[p] == nil}
	}
	who := &gitv1.Signature{Name: []byte(res.Author.Name), Email: []byte(res.Author.Email),
		When: timestamppb.New(res.Author.Date), Timezone: "+0000"}
	if err := stream.Send(&gitv1.ResolveConflictsRequest{Msg: &gitv1.ResolveConflictsRequest_Header{Header: &gitv1.ResolveConflictsHeader{
		Header: write(k), TargetBranch: heads + res.Target, ExpectedTarget: res.ExpectedTarget, Source: res.Source,
		Author: who, Committer: who, Message: []byte(res.Message), Resolutions: rs}}}); err != nil {
		return "", statusError(err)
	}
	for _, p := range paths {
		if c := res.Files[p]; c != nil {
			if err := stream.Send(&gitv1.ResolveConflictsRequest{Msg: &gitv1.ResolveConflictsRequest_Content{Content: &gitv1.FileContent{
				Data: []byte(*c), Last: true}}}); err != nil {
				return "", statusError(err)
			}
		}
	}
	r, err := stream.CloseAndRecv()
	if status.Code(err) == codes.Aborted {
		return "", server.ErrRefConflict
	}
	if err != nil {
		return "", statusError(err)
	}
	return r.GetCommitId(), nil
}

// StreamRefUpdates streams every org's branch and tag updates.
func (g *Git) StreamRefUpdates(ctx context.Context, cursor string, fn func([]server.RefEvent, string) error) error {
	st, err := g.c.Event.StreamRefUpdates(ctx, &gitv1.StreamRefUpdatesRequest{Cursor: cursor, StartAtNow: cursor == "",
		RefPrefixes: []string{"refs/heads/", "refs/tags/"}})
	if err != nil {
		return streamError(err)
	}
	for {
		r, err := st.Recv()
		if err != nil {
			return streamError(err)
		}
		evs := make([]server.RefEvent, 0, len(r.GetEvents()))
		for _, e := range r.GetEvents() {
			ev := server.RefEvent{Repo: server.RepoKey{GitdbID: e.GetRepositoryId()}, Generation: e.GetGeneration(),
				Principal: e.GetPrincipalId(), ActingFor: e.GetActingForPrincipalId(), Via: e.GetVia(), At: e.GetCommittedAt().AsTime()}
			for _, u := range e.GetUpdates() {
				ev.Updates = append(ev.Updates, server.RefUpdate{Name: u.GetName(), Old: u.GetOldTarget(), New: u.GetNewTarget(), Full: true})
			}
			evs = append(evs, ev)
		}
		if err := fn(evs, r.GetCursor()); err != nil {
			return err
		}
	}
}

// StreamGitAccess streams every org's git access records: clones, fetches
// and refusals (EventService.StreamGitAccess, M5.E2).
func (g *Git) StreamGitAccess(ctx context.Context, cursor string, fn func([]server.GitAccessRecord, string) error) error {
	st, err := g.c.Event.StreamGitAccess(ctx, &gitv1.StreamGitAccessRequest{Cursor: cursor, StartAtNow: cursor == ""})
	if err != nil {
		return streamError(err)
	}
	for {
		r, err := st.Recv()
		if err != nil {
			return streamError(err)
		}
		recs := make([]server.GitAccessRecord, 0, len(r.GetRecords()))
		for _, a := range r.GetRecords() {
			recs = append(recs, server.GitAccessRecord{ID: a.GetId(), At: a.GetAt().AsTime(), Repo: a.GetRepositoryId(),
				RepoPath: a.GetRepositoryPath(), Principal: a.GetPrincipalId(), ActingFor: a.GetActingForPrincipalId(),
				Credential: a.GetCredentialId(),
				AuthMethod: a.GetAuthMethod(), Transport: a.GetTransport(), Service: a.GetService(), Kind: a.GetKind(),
				Wants: a.GetWants(), Haves: a.GetHaves(), Shallow: a.GetShallow(), Filter: a.GetFilter(),
				BytesIn: a.GetBytesIn(), BytesOut: a.GetBytesOut(), Duration: a.GetDuration().AsDuration(),
				Outcome: a.GetOutcome(), Reason: a.GetReason(), Detail: a.GetDetail(), Ref: a.GetRef(),
				ClientIP: a.GetClientIp(), UserAgent: a.GetUserAgent(), GitProtocol: a.GetGitProtocol()})
		}
		if err := fn(recs, r.GetCursor()); err != nil {
			return err
		}
	}
}

func streamError(err error) error {
	switch status.Code(err) {
	case codes.OutOfRange:
		return server.ErrCursorLost
	case codes.Canceled:
		return context.Canceled
	}
	return statusError(err)
}

func (g *Git) SetHead(ctx context.Context, k server.RepoKey, branch string) error {
	_, err := g.c.Repository.SetHead(as(ctx), &gitv1.SetHeadRequest{Header: write(k), Branch: heads + branch})
	if err != nil {
		return statusError(err)
	}
	return nil
}

// --- repos (admin API) ---

// CreateRepo creates the repo in gitdb, then for AutoInit commits a README
// on the default branch, then points HEAD at the default branch.
// CreateOrg creates an org.
func (g *Git) CreateOrg(ctx context.Context, name string) error {
	_, err := g.c.Admin.CreateOrg(ctx, &adminv1.CreateOrgRequest{Name: name})
	if status.Code(err) == codes.AlreadyExists {
		return nil
	}
	if err != nil {
		return statusError(err)
	}
	return nil
}

func (g *Git) CreateRepo(ctx context.Context, nr server.NewRepo) (int64, error) {
	if nr.ObjectFormat != "sha1" {
		return 0, &server.Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "gitdb stores SHA-1 repos only."}
	}
	r, err := g.c.Admin.CreateRepo(ctx, &adminv1.CreateRepoRequest{Org: nr.Org, Name: nr.Name})
	if err != nil {
		return 0, statusError(err)
	}
	id := r.GetRepo().GetId()
	k := server.RepoKey{ID: nr.ID, GitdbID: id}
	if nr.AutoInit {
		if err := g.initialCommit(ctx, k, nr); err != nil {
			return id, err
		}
	}
	if err := g.SetHead(ctx, k, nr.DefaultBranch); err != nil {
		return id, err
	}
	return id, nil
}

// Fork forks src through the admin API, as the service account.
func (g *Git) Fork(ctx context.Context, src server.RepoKey, _, org, name string) (int64, error) {
	r, err := g.c.Admin.ForkRepo(ctx, &adminv1.ForkRepoRequest{Repository: repoOf(src), Org: org, Name: name})
	if err != nil {
		return 0, statusError(err)
	}
	return r.GetRepo().GetId(), nil
}

func (g *Git) initialCommit(ctx context.Context, k server.RepoKey, nr server.NewRepo) error {
	stream, err := g.c.Operation.CommitFiles(as(ctx))
	if err != nil {
		return statusError(err)
	}
	who := &gitv1.Signature{Name: []byte(nr.Author.Name), Email: []byte(nr.Author.Email),
		When: timestamppb.New(nr.Author.Date), Timezone: "+0000"}
	if err := stream.Send(&gitv1.CommitFilesRequest{Msg: &gitv1.CommitFilesRequest_Header{Header: &gitv1.CommitFilesHeader{
		Header: write(k), Branch: heads + nr.DefaultBranch, Author: who, Committer: who,
		Message: []byte("Initial commit\n"),
		Actions: []*gitv1.FileAction{{Kind: gitv1.FileAction_KIND_CREATE, Path: []byte("README.md")}},
	}}}); err != nil {
		return statusError(err)
	}
	if err := stream.Send(&gitv1.CommitFilesRequest{Msg: &gitv1.CommitFilesRequest_Content{Content: &gitv1.FileContent{
		Data: []byte("# " + nr.Name + "\n"), Last: true}}}); err != nil {
		return statusError(err)
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		return statusError(err)
	}
	return nil
}

// RenameRepo renames the repo within its org. gitdb keeps the old path
// working for redirect (0: not at all).
func (g *Git) RenameRepo(ctx context.Context, k server.RepoKey, to string, redirect time.Duration) error {
	_, err := g.c.Admin.RenameRepo(ctx, &adminv1.RenameRepoRequest{Repository: repoOf(k), Name: to,
		Redirect: durationpb.New(redirect)})
	if err != nil {
		return statusError(err)
	}
	return nil
}

// OfferTransfer offers the repo to toOrg under its own name, for gitdb's
// default 7 days, and returns when the offer lapses.
func (g *Git) OfferTransfer(ctx context.Context, k server.RepoKey, toOrg string) (time.Time, error) {
	r, err := g.c.Admin.OfferTransfer(ctx, &adminv1.OfferTransferRequest{Repository: repoOf(k), ToOrg: toOrg})
	if err != nil {
		return time.Time{}, statusError(err)
	}
	return r.GetTransfer().GetExpiresAt().AsTime(), nil
}

// AcceptTransfer accepts the offer for toOrg; gitdb's reconciler then
// moves the repo.
func (g *Git) AcceptTransfer(ctx context.Context, k server.RepoKey, toOrg string) error {
	if _, err := g.c.Admin.AcceptTransfer(ctx, &adminv1.AcceptTransferRequest{Org: toOrg, RepoId: k.GitdbID}); err != nil {
		return statusError(err)
	}
	return nil
}

// CancelTransfer withdraws (org is the repo's) or declines (org is the
// receiving one) an offer not yet accepted.
func (g *Git) CancelTransfer(ctx context.Context, k server.RepoKey, org string) error {
	if _, err := g.c.Admin.CancelTransfer(ctx, &adminv1.CancelTransferRequest{Org: org, RepoId: k.GitdbID}); err != nil {
		return statusError(err)
	}
	return nil
}

// --- users ---

// User is a gitdb user.
type User struct {
	ID       int64
	Name     string
	Disabled bool
}

func user(u *adminv1.User) User {
	return User{ID: u.GetId(), Name: u.GetName(), Disabled: u.GetDisabled()}
}

// CreateUser creates a gitdb user named login (lowercased: gitdb's names
// are). If gitdb has one already, as when an earlier sync created it and
// then failed to record its id, it returns that one. It needs a site-admin
// forge.
func (g *Git) CreateUser(ctx context.Context, login string) (User, error) {
	name := strings.ToLower(login)
	r, err := g.c.Admin.CreateUser(ctx, &adminv1.CreateUserRequest{Name: name})
	if status.Code(err) == codes.AlreadyExists {
		return g.GetUser(ctx, name)
	}
	if err != nil {
		return User{}, statusError(err)
	}
	return user(r.GetUser()), nil
}

// GetUser is the gitdb user named name. An unknown name, or one an org
// holds, is a 404 problem.
func (g *Git) GetUser(ctx context.Context, name string) (User, error) {
	r, err := g.c.Admin.GetUser(ctx, &adminv1.GetUserRequest{Name: name})
	if err != nil {
		return User{}, statusError(err)
	}
	return user(r.GetUser()), nil
}

// SyncPrincipals creates the users and bots gitdb doesn't know yet and
// records their gitdb ids, so the AuthzProvider can name them. With an
// issuer (Hagane's URL, as gitdb trusts it) it also links each one's
// subject, its principal id, so the git tokens Hagane signs authenticate
// it. pool must be able to write principals (the migrator's). It returns
// how many it changed. One gitdb refuses (a login a gitdb org holds) is
// skipped and named in the error, and the rest are synced: one stuck
// principal doesn't keep everyone after it out of gitdb.
func (g *Git) SyncPrincipals(ctx context.Context, pool *pgxpool.Pool, issuer string) (int, error) {
	q := db.New(pool)
	n := 0
	var after uuid.UUID
	var refused []error
	for {
		batch, err := q.UnsyncedPrincipals(ctx, db.UnsyncedPrincipalsParams{Issuer: issuer, After: after, Lim: 100})
		if err != nil {
			return n, err
		}
		if len(batch) == 0 {
			return n, errors.Join(refused...)
		}
		for _, p := range batch {
			after = p.ID
			name := strings.ToLower(p.Login)
			if p.GitdbID == 0 {
				u, err := g.CreateUser(ctx, p.Login)
				var pr *server.Problem
				if errors.As(err, &pr) && pr.Status < 500 {
					refused = append(refused, fmt.Errorf("gitdb: sync %s: %w", p.Login, err))
					continue
				}
				if err != nil {
					return n, fmt.Errorf("gitdb: sync %s: %w", p.Login, err)
				}
				if u.Disabled {
					// A gitdb admin disabled it: that may be deliberate, so the
					// sync doesn't undo it. Hagane still names it.
					slog.Warn("gitdb: synced user is disabled in gitdb", "login", p.Login, "gitdb_id", u.ID)
				}
				if err := q.SetPrincipalGitdbID(ctx, db.SetPrincipalGitdbIDParams{ID: p.ID, GitdbID: u.ID}); err != nil {
					return n, err
				}
				name = u.Name
			}
			if issuer != "" {
				if err := g.LinkIdentity(ctx, name, issuer, p.ID.String()); err != nil {
					return n, fmt.Errorf("gitdb: link %s: %w", p.Login, err)
				}
				if err := q.SetPrincipalGitdbIssuer(ctx, db.SetPrincipalGitdbIssuerParams{ID: p.ID, Issuer: issuer}); err != nil {
					return n, err
				}
			}
			n++
		}
	}
}

// LinkIdentity links issuer's subject to the gitdb user, so that issuer's
// user tokens for subject authenticate it. Linking again is a no-op.
func (g *Git) LinkIdentity(ctx context.Context, user, issuer, subject string) error {
	_, err := g.c.Admin.LinkIdentity(ctx, &adminv1.LinkIdentityRequest{User: user, Issuer: issuer, Subject: subject})
	if err != nil {
		return statusError(err)
	}
	return nil
}

// UnlinkIdentity removes the link; the subject's tokens stop working at once.
func (g *Git) UnlinkIdentity(ctx context.Context, issuer, subject string) error {
	_, err := g.c.Admin.UnlinkIdentity(ctx, &adminv1.UnlinkIdentityRequest{Issuer: issuer, Subject: subject})
	if err != nil {
		return statusError(err)
	}
	return nil
}

// ErrNotTrusted is CheckIssuer's answer when gitdb doesn't accept Hagane's
// tokens.
var ErrNotTrusted = errors.New("gitdb doesn't trust Hagane's tokens")

// CheckIssuer says whether gitdb trusts issuer's user tokens for audience.
func (g *Git) CheckIssuer(ctx context.Context, issuer, audience string) error {
	r, err := g.c.Admin.GetIssuer(ctx, &adminv1.GetIssuerRequest{Issuer: issuer})
	if status.Code(err) == codes.NotFound {
		return fmt.Errorf("%w: run gitdb issuer add --oidc %s --audience %s --user-tokens", ErrNotTrusted, issuer, audience)
	}
	if err != nil {
		return statusError(err)
	}
	is := r.GetIssuer()
	switch {
	case is.GetDisabled():
		return fmt.Errorf("%w: the issuer is disabled in gitdb", ErrNotTrusted)
	case !is.GetUserTokens():
		return fmt.Errorf("%w: the issuer lacks --user-tokens", ErrNotTrusted)
	case is.GetAudience() != audience:
		return fmt.Errorf("%w: gitdb expects audience %q, Hagane signs for %q", ErrNotTrusted, is.GetAudience(), audience)
	case is.GetAutoProvision():
		// Unlinking would let the next token provision a fresh user.
		slog.Warn("gitdb: Hagane's issuer has auto_provision on; Hagane links users itself, so turn it off")
	}
	return nil
}

// ErrNoActAs is CheckActAs's answer when gitdb won't let Hagane act for
// its users.
var ErrNoActAs = errors.New("Hagane's gitdb service account lacks act_as")

// probeUser is no gitdb user (a login can't start with "-"), so naming it
// costs gitdb one lookup and changes nothing.
const probeUser = "-hagane-act-as-probe"

// CheckActAs says whether the service account may act for users. gitdb
// can't be asked directly, but it checks act_as before it looks the user
// up, so acting for a user that doesn't exist tells: "needs act_as"
// without it, "no active user" with it.
func (g *Git) CheckActAs(ctx context.Context) error {
	_, err := g.c.Repository.Exists(client.ActingFor(ctx, probeUser),
		&gitv1.ExistsRequest{Header: &gitv1.ReadHeader{Repository: &gitv1.Repository{Repo: &gitv1.Repository_Id{Id: 1}}}})
	st, _ := status.FromError(err)
	switch {
	case err == nil:
		return nil
	case st.Code() == codes.PermissionDenied && strings.Contains(st.Message(), "act_as"):
		return fmt.Errorf("%w: run gitdb service-account act-as <org> <name> on", ErrNoActAs)
	case st.Code() == codes.PermissionDenied:
		return nil // the probe user isn't there, as it never is
	}
	return statusError(err)
}

// ProvisionUser is CreateUser for SCIM (scim.Gitdb): login's gitdb user,
// made or found, by id and name.
func (g *Git) ProvisionUser(ctx context.Context, login string) (int64, string, error) {
	u, err := g.CreateUser(ctx, login)
	if err != nil {
		return 0, "", err
	}
	if u.Disabled {
		slog.Warn("gitdb: provisioned user is disabled in gitdb", "login", login, "gitdb_id", u.ID)
	}
	return u.ID, u.Name, nil
}

// historyDiffs is how many commits History diffs at once.
const historyDiffs = 8

// History walks ListCommits, then lists each commit's changed paths: one
// FileList against its first parent (paths only, so no blob is read but
// to detect renames), or for a root commit a CommitDiff against the empty
// tree with no patches. Each commit is diffed once, then cached.
func (g *Git) History(ctx context.Context, k server.RepoKey, commit string, n int, firstParent bool) ([]server.HistoryCommit, error) {
	var cs []*gitv1.Commit
	token := ""
	for len(cs) < n {
		r, err := g.c.Commit.ListCommits(as(ctx), &gitv1.ListCommitsRequest{Header: read(k),
			Filter: &gitv1.CommitFilter{Revision: commit, FirstParent: firstParent, NoMerges: !firstParent},
			Page:   &gitv1.Page{Size: int32(min(n-len(cs), 1000)), Token: token}}) // #nosec G115 -- from 1 to 1000
		if err != nil {
			return nil, statusError(err)
		}
		cs = append(cs, r.GetCommits()...)
		if token = r.GetNextPageToken(); token == "" || len(r.GetCommits()) == 0 {
			break
		}
	}
	cs = cs[:min(len(cs), n)]
	out := make([]server.HistoryCommit, len(cs))
	eg, ectx := errgroup.WithContext(ctx)
	eg.SetLimit(historyDiffs)
	for i, c := range cs {
		out[i].ID = c.GetId()
		eg.Go(func() error {
			chs, err := g.changed(ectx, k, c)
			out[i].Changes = chs
			return err
		})
	}
	if err := eg.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

// changed is c's changed paths against its first parent.
func (g *Git) changed(ctx context.Context, k server.RepoKey, c *gitv1.Commit) ([]server.PathChange, error) {
	return g.changes.Get(ctx, fmt.Sprintf("%d:%s", k.GitdbID, c.GetId()), func(ctx context.Context) ([]server.PathChange, error) {
		return g.listChanges(ctx, k, c)
	})
}

// listChanges is changed, from gitdb.
func (g *Git) listChanges(ctx context.Context, k server.RepoKey, c *gitv1.Commit) ([]server.PathChange, error) {
	var files []*gitv1.FileStat
	if ps := c.GetParentIds(); len(ps) > 0 {
		r, err := g.c.Diff.FileList(as(ctx), &gitv1.FileListRequest{Header: read(k), Base: ps[0], Head: c.GetId(), PathsOnly: true})
		if err != nil {
			return nil, statusError(err)
		}
		files = r.GetFiles()
	} else {
		stream, err := g.c.Diff.CommitDiff(as(ctx), &gitv1.CommitDiffRequest{Header: read(k), Revision: c.GetId(),
			Options: &gitv1.DiffOptions{MaxPatchBytes: 1, MaxFiles: 1}})
		if err != nil {
			return nil, statusError(err)
		}
		for {
			m, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, statusError(err)
			}
			for _, f := range m.GetFiles() {
				files = append(files, &gitv1.FileStat{Status: f.GetStatus(), OldPath: f.GetOldPath(), NewPath: f.GetNewPath()})
			}
		}
	}
	out := make([]server.PathChange, 0, len(files))
	for _, f := range files {
		ch := server.PathChange{Path: string(f.GetNewPath())}
		switch f.GetStatus() {
		case gitv1.FileStatus_FILE_STATUS_DELETED:
			ch.Path = string(f.GetOldPath())
		case gitv1.FileStatus_FILE_STATUS_ADDED, gitv1.FileStatus_FILE_STATUS_COPIED:
			ch.Added = true
		case gitv1.FileStatus_FILE_STATUS_RENAMED:
			ch.From = string(f.GetOldPath())
		}
		if ch.Path == "" {
			ch.Path = string(f.GetOldPath())
		}
		out = append(out, ch)
	}
	return out, nil
}

// AddSSHKey registers an SSH public key for the gitdb user owner. A
// non-zero scope.Repo makes it a deploy key of that gitdb repo, which
// gitdb caps at read unless scope.Write. A live key with the same
// fingerprint is server.ErrSSHKeyExists.
func (g *Git) AddSSHKey(ctx context.Context, owner, publicKey, description string, scope server.SSHKeyScope) (int64, error) {
	req := &adminv1.AddSSHKeyRequest{Principal: owner, PublicKey: publicKey, Description: description}
	if scope.Repo != 0 {
		role := "read"
		if scope.Write {
			role = "write"
		}
		req.Scope = &adminv1.CredentialScope{RepositoryIds: []int64{scope.Repo}, MaxRole: role}
	}
	r, err := g.c.Admin.AddSSHKey(ctx, req)
	if status.Code(err) == codes.AlreadyExists {
		return 0, server.ErrSSHKeyExists
	}
	if err != nil {
		return 0, statusError(err)
	}
	return r.GetKey().GetId(), nil
}

// AddSSHCA trusts an SSH user-certificate authority in gitdb, site-wide:
// Hagane decides which enterprise, orgs and users its certificates reach.
func (g *Git) AddSSHCA(ctx context.Context, publicKey string) (int64, error) {
	r, err := g.c.Admin.AddSSHCA(ctx, &adminv1.AddSSHCARequest{PublicKey: publicKey})
	if status.Code(err) == codes.AlreadyExists {
		return 0, server.ErrSSHCAExists
	}
	if err != nil {
		return 0, statusError(err)
	}
	return r.GetId(), nil
}

// DisableSSHCA stops gitdb trusting a CA; one it doesn't have (or has
// disabled already) is no error.
func (g *Git) DisableSSHCA(ctx context.Context, id int64) error {
	_, err := g.c.Admin.DisableSSHCA(ctx, &adminv1.DisableSSHCARequest{Id: id})
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return statusError(err)
	}
	return nil
}

// OwnedSSHKeys lists the gitdb user owner's live SSH keys.
func (g *Git) OwnedSSHKeys(ctx context.Context, owner string) ([]server.GitdbSSHKey, error) {
	r, err := g.c.Admin.ListSSHKeys(ctx, &adminv1.ListSSHKeysRequest{Principal: owner})
	if err != nil {
		return nil, statusError(err)
	}
	out := make([]server.GitdbSSHKey, 0, len(r.GetKeys()))
	for _, k := range r.GetKeys() {
		out = append(out, server.GitdbSSHKey{ID: k.GetId(), Fingerprint: k.GetFingerprint()})
	}
	return out, nil
}

// RevokeSSHKey revokes a key by gitdb's id; one already gone is no error.
func (g *Git) RevokeSSHKey(ctx context.Context, id int64) error {
	_, err := g.c.Admin.RevokeSSHKey(ctx, &adminv1.RevokeSSHKeyRequest{Id: id})
	if err == nil || status.Code(err) == codes.NotFound {
		return nil
	}
	return statusError(err)
}

// --- secret scanning (admin API) ---

func gitdbRepo(id int64) *gitv1.Repository {
	return &gitv1.Repository{Repo: &gitv1.Repository_Id{Id: id}}
}

// RepoProtection is gitdb repo id's protection level.
func (g *Git) RepoProtection(ctx context.Context, repo int64) (string, error) {
	r, err := g.c.Admin.GetRepo(ctx, &adminv1.GetRepoRequest{Repository: gitdbRepo(repo)})
	if err != nil {
		return "", statusError(err)
	}
	return r.GetRepo().GetProtectionLevel(), nil
}

// SetRepoProtection sets it, and gives the level gitdb now has.
func (g *Git) SetRepoProtection(ctx context.Context, repo int64, level string) (string, error) {
	r, err := g.c.Admin.SetRepoProtection(ctx, &adminv1.SetRepoProtectionRequest{Repository: gitdbRepo(repo), Level: level})
	if status.Code(err) == codes.InvalidArgument || status.Code(err) == codes.FailedPrecondition {
		return "", server.ProtectionRefused(status.Convert(err).Message())
	}
	if err != nil {
		return "", statusError(err)
	}
	return r.GetRepo().GetProtectionLevel(), nil
}

// SecretFindings lists gitdb repo id's findings, in state when it's set.
func (g *Git) SecretFindings(ctx context.Context, repo int64, state string) ([]server.SecretFinding, error) {
	r, err := g.c.Admin.ListSecretFindings(ctx, &adminv1.ListSecretFindingsRequest{Repository: gitdbRepo(repo), State: state})
	if err != nil {
		return nil, statusError(err)
	}
	out := make([]server.SecretFinding, len(r.GetFindings()))
	for i, f := range r.GetFindings() {
		out[i] = server.SecretFinding{ID: f.GetId(), Rule: f.GetRuleId(), Category: f.GetCategory(), Path: f.GetPath(),
			Line: int(f.GetLine()), Commit: f.GetCommit(), State: f.GetState(), BypassReason: f.GetBypassReason(),
			Pusher: f.GetPusher(), Created: f.GetCreatedAt().AsTime()}
	}
	return out, nil
}

// ResolveSecretFinding closes one of the repo's findings as state. One
// that is closed, or was blocked, is server.ErrFindingClosed.
func (g *Git) ResolveSecretFinding(ctx context.Context, repo, id int64, state string) error {
	_, err := g.c.Admin.ResolveSecretFinding(ctx, &adminv1.ResolveSecretFindingRequest{Repository: gitdbRepo(repo), Id: id, State: state})
	switch status.Code(err) {
	case codes.OK:
		return nil
	case codes.InvalidArgument, codes.FailedPrecondition:
		return server.ErrFindingClosed
	}
	return statusError(err)
}

// CreateBypassApproval issues a single-use bypass approval for the repo.
func (g *Git) CreateBypassApproval(ctx context.Context, repo int64, note string, ttl time.Duration) (server.BypassApproval, error) {
	r, err := g.c.Admin.CreateBypassApproval(ctx, &adminv1.CreateBypassApprovalRequest{Repository: gitdbRepo(repo), Note: note,
		ExpiresIn: durationpb.New(ttl)})
	if err != nil {
		return server.BypassApproval{}, statusError(err)
	}
	return server.BypassApproval{ID: r.GetId(), PushOption: r.GetPushOption(), Expires: r.GetExpiresAt().AsTime()}, nil
}

// Backup is gitdb's database as a cut sees it (backup.Database): restore
// points and WAL archiving through AdminService, as the forge's service
// account, a site admin.
type Backup struct{ G *Git }

// RestorePoint implements backup.Database.
func (b Backup) RestorePoint(ctx context.Context, name string) (backup.Point, error) {
	r, err := b.G.c.Admin.CreateRestorePoint(ctx, &adminv1.CreateRestorePointRequest{Name: name})
	if err != nil {
		return backup.Point{}, statusError(err)
	}
	return backup.Point{LSN: r.GetLsn(), Timeline: r.GetTimeline(), WALFile: r.GetWalFile(), Created: r.GetCreatedAt().AsTime()}, nil
}

// Archive implements backup.Database.
func (b Backup) Archive(ctx context.Context) (backup.Archive, error) {
	r, err := b.G.c.Admin.GetWALArchive(ctx, &adminv1.GetWALArchiveRequest{})
	if err != nil {
		return backup.Archive{}, statusError(err)
	}
	a := backup.Archive{Archiving: r.GetArchiving(), LastWAL: r.GetLastArchivedWal(), Failed: r.GetArchiveFailed(),
		CurrentWAL: r.GetCurrentWalFile(), Now: r.GetNow().AsTime()}
	if r.GetLastArchivedAt() != nil {
		a.LastAt = r.GetLastArchivedAt().AsTime()
	}
	return a, nil
}

// ErrNoGetVersion: gitdb is older than its read-only switch (schema 46 before
// gitdb squashed its migrations; every schema since has it).
var ErrNoGetVersion = errors.New("gitdb: no GetVersion (a gitdb older than its read-only switch)")

// GitdbSource is what Hagane records as the source of gitdb's read-only:
// it clears only what it turned on.
const GitdbSource = "hagane"

// GitdbState implements server.GitdbSwitch: gitdb's read-only, its build
// and its schema, from AdminService.GetVersion.
func (g *Git) GitdbState(ctx context.Context) (server.GitdbState, error) {
	r, err := g.c.Admin.GetVersion(ctx, &adminv1.GetVersionRequest{})
	if status.Code(err) == codes.Unimplemented {
		return server.GitdbState{}, ErrNoGetVersion
	}
	if err != nil {
		return server.GitdbState{}, statusError(err)
	}
	m := r.GetMode()
	st := server.GitdbState{Version: r.GetVersion(), Revision: r.GetRevision(), Schema: int64(r.GetSchemaVersion()),
		BinarySchema: int64(r.GetBinarySchemaVersion()), MinBinary: int64(r.GetMinBinary()),
		ReadOnly: m.GetReadOnly(), Source: m.GetSource(), Reason: m.GetReason()}
	if m.GetSince() != nil {
		st.Since = m.GetSince().AsTime()
	}
	return st, nil
}

// SetGitdbReadOnly implements server.GitdbSwitch, as the forge's service
// account (a site admin), with GitdbSource as the source.
func (g *Git) SetGitdbReadOnly(ctx context.Context, on bool, reason string) error {
	if _, err := g.c.Admin.SetReadOnly(ctx, &adminv1.SetReadOnlyRequest{ReadOnly: on, Reason: reason, Source: GitdbSource}); err != nil {
		return statusError(err)
	}
	return nil
}

// i32 is n for a gitdb request's int32 field: a page size, a match limit
// or a line number, held between 0 and MaxInt32 so a huge one doesn't
// wrap to a negative one.
func i32(n int) int32 {
	switch {
	case n < 0:
		return 0
	case n > math.MaxInt32:
		return math.MaxInt32
	}
	return int32(n)
}
