// Package gitdb is Hagane's gitdb: server.Git on gitdb's public gRPC API
// (gitdb.git.v1, through github.com/hyperspike/gitdb/api) and its admin
// REST API, which creates and renames repos.
//
// Hagane calls as its forge service account. Repos are addressed by
// gitdb's int64 id, which renames and transfers keep. Hagane authorizes
// every request before it gets here, so gitdb's own refusals
// (PERMISSION_DENIED from a ref rule, FAILED_PRECONDITION on an archived
// repo) come back as problems with gitdb's message.
package gitdb

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/hyperspike/gitdb/api/client"
	gitv1 "github.com/hyperspike/gitdb/api/gen/gitdb/git/v1"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Config says where gitdb is and how Hagane authenticates to it.
type Config struct {
	// Addr is the router's public gRPC address (host:port).
	Addr string
	// AdminURL is the admin REST base, e.g. https://gitdb.example.com.
	AdminURL string
	// Token is the forge service account's credential.
	Token string
	// Insecure dials gRPC without TLS (tests, unix sockets).
	Insecure bool
	// HTTP is the admin API's client; http.DefaultClient if nil.
	HTTP *http.Client
}

// Git implements server.Git on gitdb.
type Git struct {
	c     *client.Client
	admin string
	token string
	http  *http.Client
	files fileLists
}

var _ server.Git = (*Git)(nil)

// New dials gitdb lazily (the connection is made on the first call).
func New(cfg Config) (*Git, error) {
	opts := []client.Option{client.WithToken(cfg.Token)}
	if cfg.Insecure {
		opts = append(opts, client.WithInsecure())
	}
	c, err := client.New(cfg.Addr, opts...)
	if err != nil {
		return nil, err
	}
	h := cfg.HTTP
	if h == nil {
		h = http.DefaultClient
	}
	return &Git{c: c, admin: strings.TrimRight(cfg.AdminURL, "/"), token: cfg.Token, http: h,
		files: fileLists{m: map[string][]*gitv1.FileStat{}}}, nil
}

// Close closes the connection.
func (g *Git) Close() error { return g.c.Close() }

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
	r, err := g.c.View.GetTreeView(ctx, &gitv1.GetTreeViewRequest{Header: read(k), Revision: ref, Path: []byte(dir),
		Page: &gitv1.Page{Size: int32(limit), Token: token}, CountCommits: count})
	if err != nil {
		return api.TreeView{}, server.Pin{}, statusError(err)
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
	return view, pin(r.GetHeader()), nil
}

// blobLimit is the blob page's cap, as the spike set it.
const blobLimit = 1 << 20

func (g *Git) BlobView(ctx context.Context, k server.RepoKey, ref, p string) (api.BlobView, server.Pin, error) {
	r, err := g.c.View.GetBlobView(ctx, &gitv1.GetBlobViewRequest{Header: read(k), Revision: ref, Path: []byte(p), Limit: blobLimit})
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

// RawBlob streams a file's whole content. The first message is read before
// returning, so a missing path is an error here and not a broken body.
func (g *Git) RawBlob(ctx context.Context, k server.RepoKey, ref, p string) (io.Reader, int64, server.Pin, error) {
	ctx, cancel := context.WithCancel(ctx)
	stream, err := g.c.Blob.GetBlob(ctx, &gitv1.GetBlobRequest{Header: read(k), Revision: ref, Path: []byte(p)})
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

func (g *Git) CommitView(ctx context.Context, k server.RepoKey, id string) (api.CommitView, server.Pin, error) {
	var (
		c     *gitv1.GetCommitResponse
		view  = api.CommitView{Files: []api.FileDiff{}}
		eg, _ = errgroup.WithContext(ctx)
	)
	eg.Go(func() (err error) {
		c, err = g.c.Commit.GetCommit(ctx, &gitv1.GetCommitRequest{Header: read(k), Revision: id})
		return err
	})
	eg.Go(func() error {
		stream, err := g.c.Diff.CommitDiff(ctx, &gitv1.CommitDiffRequest{Header: read(k), Revision: id})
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
	r, err := g.c.View.GetCompareView(ctx, &gitv1.GetCompareViewRequest{Header: read(k), Base: base, Head: head,
		MergeBase: threeDot, CheckMergeable: mergeable})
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

// fileLists caches a comparison's file list by its two commit ids, which
// fix it for good, so paging a PR's files lists them once.
type fileLists struct {
	mu sync.Mutex
	m  map[string][]*gitv1.FileStat
}

const fileListsMax = 1024

func (f *fileLists) get(key string) ([]*gitv1.FileStat, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[key]
	return v, ok
}

func (f *fileLists) put(key string, v []*gitv1.FileStat) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.m) >= fileListsMax {
		clear(f.m) // crude, and enough until a real LRU is wanted
	}
	f.m[key] = v
}

// CompareFiles is one page of a comparison's patches: the file list (cached
// by the two ids), then CompareDiff limited to the page's paths.
func (g *Git) CompareFiles(ctx context.Context, k server.RepoKey, baseID, headID string, offset, limit int) ([]api.FileDiff, int, server.Pin, error) {
	key := fmt.Sprintf("%d\x00%s\x00%s", k.GitdbID, baseID, headID)
	list, ok := g.files.get(key)
	if !ok {
		r, err := g.c.Diff.FileList(ctx, &gitv1.FileListRequest{Header: read(k), Base: baseID, Head: headID})
		if err != nil {
			return nil, 0, server.Pin{}, statusError(err)
		}
		list = r.GetFiles()
		g.files.put(key, list)
	}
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
	stream, err := g.c.Diff.CompareDiff(ctx, &gitv1.CompareDiffRequest{Header: read(k), Base: baseID, Head: headID, Options: opts})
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
	stream, err := g.c.Blame.Blame(ctx, &gitv1.BlameRequest{Header: read(k), Revision: ref, Path: []byte(p),
		FirstLine: int32(from), LastLine: int32(to)})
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
	// range's commit is not it. Resolve it, cheaply.
	c, err := g.c.Commit.GetCommit(ctx, &gitv1.GetCommitRequest{Header: read(k), Revision: ref})
	if err != nil {
		return api.BlameView{}, server.Pin{}, statusError(err)
	}
	view.CommitId = c.GetCommit().GetId()
	return view, pn, nil
}

// Generation is the repo's generation, from the cheapest read. The ref
// event stream will keep it in PostgreSQL instead (no gitdb call).
func (g *Git) Generation(ctx context.Context, k server.RepoKey) (int64, error) {
	r, err := g.c.Repository.Exists(ctx, &gitv1.ExistsRequest{Header: read(k)})
	if err != nil {
		return 0, statusError(err)
	}
	return r.GetHeader().GetGeneration(), nil
}

// --- refs ---

const heads = "refs/heads/"

func (g *Git) ListBranches(ctx context.Context, k server.RepoKey, token string, limit int) ([]server.Ref, string, error) {
	r, err := g.c.Ref.ListRefs(ctx, &gitv1.ListRefsRequest{Header: read(k), Prefixes: []string{heads},
		Page: &gitv1.Page{Size: int32(limit), Token: token}})
	if err != nil {
		return nil, "", statusError(err)
	}
	out := make([]server.Ref, 0, len(r.GetRefs()))
	for _, ref := range r.GetRefs() {
		out = append(out, server.Ref{Name: strings.TrimPrefix(ref.GetName(), heads), Commit: ref.GetTarget()})
	}
	return out, r.GetNextPageToken(), nil
}

func (g *Git) Branch(ctx context.Context, k server.RepoKey, name string) (string, bool, error) {
	r, err := g.c.Ref.FindBranch(ctx, &gitv1.FindBranchRequest{Header: read(k), Name: heads + name})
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

func (g *Git) UpdateRefs(ctx context.Context, k server.RepoKey, updates ...server.RefUpdate) error {
	req := &gitv1.UpdateRefsRequest{Header: write(k)}
	for _, u := range updates {
		req.Changes = append(req.Changes, &gitv1.RefChange{Name: heads + u.Name, OldTarget: u.Old, NewTarget: u.New})
	}
	_, err := g.c.Ref.UpdateRefs(ctx, req)
	if err != nil {
		return statusError(err)
	}
	return nil
}

func (g *Git) SetHead(ctx context.Context, k server.RepoKey, branch string) error {
	_, err := g.c.Repository.SetHead(ctx, &gitv1.SetHeadRequest{Header: write(k), Branch: heads + branch})
	if err != nil {
		return statusError(err)
	}
	return nil
}

// --- repos (admin API) ---

// adminCall makes one admin API call and decodes a JSON answer into out.
func (g *Git) adminCall(ctx context.Context, method, p string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.admin+p, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+g.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.http.Do(req)
	if err != nil {
		return &server.Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Title: "Service Unavailable",
			Detail: "gitdb is unreachable."}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var e struct{ Error string }
		_ = json.Unmarshal(raw, &e)
		switch resp.StatusCode {
		case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict:
			return &server.Problem{Status: resp.StatusCode, Code: "gitdb_refused", Title: http.StatusText(resp.StatusCode), Detail: e.Error}
		}
		return fmt.Errorf("gitdb admin %s %s: %d %s", method, p, resp.StatusCode, e.Error)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// CreateRepo creates the repo in gitdb, then for AutoInit commits a README
// on the default branch, then points HEAD at the default branch.
func (g *Git) CreateRepo(ctx context.Context, nr server.NewRepo) (int64, error) {
	if nr.ObjectFormat != "sha1" {
		return 0, &server.Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "gitdb stores SHA-1 repos only."}
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := g.adminCall(ctx, http.MethodPost, "/api/v1/orgs/"+url.PathEscape(nr.Org)+"/repos",
		map[string]any{"name": nr.Name}, &created); err != nil {
		return 0, err
	}
	k := server.RepoKey{ID: nr.ID, GitdbID: created.ID}
	if nr.AutoInit {
		if err := g.initialCommit(ctx, k, nr); err != nil {
			return created.ID, err
		}
	}
	if err := g.SetHead(ctx, k, nr.DefaultBranch); err != nil {
		return created.ID, err
	}
	return created.ID, nil
}

func (g *Git) initialCommit(ctx context.Context, k server.RepoKey, nr server.NewRepo) error {
	stream, err := g.c.Operation.CommitFiles(ctx)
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

// RenameRepo renames within the org. gitdb keeps the old path working for
// redirect (0: not at all).
func (g *Git) RenameRepo(ctx context.Context, org, from, to string, redirect time.Duration) error {
	return g.adminCall(ctx, http.MethodPost,
		"/api/v1/orgs/"+url.PathEscape(org)+"/repos/"+url.PathEscape(from)+"/rename",
		map[string]any{"name": to, "redirect_seconds": int64(redirect / time.Second)}, nil)
}

// --- users ---

// User is a gitdb user as the admin API reports it.
type User struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Disabled bool   `json:"disabled"`
}

// CreateUser creates a gitdb user named login (lowercased: gitdb's names
// are). If gitdb has one already, as when an earlier sync created it and
// then failed to record its id, it returns that one. It needs a site-admin
// forge.
func (g *Git) CreateUser(ctx context.Context, login string) (User, error) {
	name := strings.ToLower(login)
	var u User
	err := g.adminCall(ctx, http.MethodPost, "/api/v1/users", map[string]any{"name": name}, &u)
	var p *server.Problem
	if errors.As(err, &p) && p.Status == http.StatusConflict {
		return g.GetUser(ctx, name)
	}
	return u, err
}

// GetUser is the gitdb user named name. An unknown name, or one an org
// holds, is a 404 problem.
func (g *Git) GetUser(ctx context.Context, name string) (User, error) {
	var u User
	err := g.adminCall(ctx, http.MethodGet, "/api/v1/users/"+url.PathEscape(name), nil, &u)
	return u, err
}

// SyncPrincipals creates the users and bots gitdb doesn't know yet and
// records their gitdb ids, so the AuthzProvider can name them. pool must be
// able to write principals (the migrator's). It returns how many it synced.
func (g *Git) SyncPrincipals(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	q := db.New(pool)
	n := 0
	for {
		batch, err := q.UnsyncedPrincipals(ctx, 100)
		if err != nil {
			return n, err
		}
		if len(batch) == 0 {
			return n, nil
		}
		for _, p := range batch {
			u, err := g.CreateUser(ctx, p.Login)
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
			n++
		}
	}
}
