package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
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
//	Generation   PostgreSQL: the repo's last gitdb generation, from the ref event
//	             stream (no gitdb call)
//
// Every answer carries the generation gitdb served it at (Pin), which is what
// makes ETags cheap: see etagFor.
type Git interface {
	TreeView(ctx context.Context, repo, ref, path string, offset, limit int, count bool) (api.TreeView, Pin, error)
	BlobView(ctx context.Context, repo, ref, path string) (api.BlobView, Pin, error)
	RawBlob(ctx context.Context, repo, ref, path string) (io.Reader, int64, Pin, error)
	CommitView(ctx context.Context, repo, id string) (api.CommitView, Pin, error)
	CompareView(ctx context.Context, repo, base, head string, threeDot, mergeable bool) (api.CompareView, Pin, error)
	CompareFiles(ctx context.Context, repo, baseID, headID string, offset, limit int) ([]api.FileDiff, int, Pin, error)
	Blame(ctx context.Context, repo, ref, path string, from, to int) (api.BlameView, Pin, error)
	Generation(ctx context.Context, repo string) (int64, error)

	// Repos and refs:
	//
	//	CreateRepo    gitdb's admin API (POST /api/v1/orgs/{org}/repos), then
	//	              OperationService.CommitFiles for auto_init
	//	SetHead       RepositoryService.SetHead
	//	ListBranches  RefService.ListRefs (prefix refs/heads/, paginated)
	//	Branch        RefService.FindBranch
	//	UpdateRefs    RefService.UpdateRefs: one transaction, each update a
	//	              compare-and-set on its old value
	CreateRepo(ctx context.Context, repo, objectFormat, defaultBranch string, autoInit bool) error
	SetHead(ctx context.Context, repo, branch string) error
	ListBranches(ctx context.Context, repo, after string, limit int) (refs []Ref, more bool, err error)
	Branch(ctx context.Context, repo, name string) (commit string, ok bool, err error)
	UpdateRefs(ctx context.Context, repo string, updates ...RefUpdate) error
}

// Ref is a branch and its commit.
type Ref struct{ Name, Commit string }

// RefUpdate moves a branch from Old to New. Old "" means the branch must
// not exist; New "" deletes it.
type RefUpdate struct{ Name, Old, New string }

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
func (s *Server) notModified(ctx context.Context, repo, ifNoneMatch string, fixed bool, op string, parts ...string) (string, bool, error) {
	if ifNoneMatch == "" {
		return "", false, nil
	}
	var gen int64
	if !fixed {
		var err error
		if gen, err = s.git.Generation(ctx, repo); err != nil {
			return "", false, err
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
	offset, err := pageOf(p.Cursor)
	if err != nil {
		return nil, err
	}
	parts := []string{p.Ref, p.Path, p.Cursor, strconv.Itoa(limitOr(p.Limit)), strconv.FormatBool(p.CountCommits)}
	fixed := immutable(p.Ref)
	if etag, ok, err := s.notModified(ctx, r.ID, p.IfNoneMatch, fixed, "tree", parts...); err != nil || ok {
		return api.GetTree304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	view, pin, err := s.git.TreeView(ctx, r.ID, p.Ref, p.Path, offset, limitOr(p.Limit), p.CountCommits)
	if err != nil {
		return nil, err
	}
	if end := offset + len(view.Entries); end < view.TotalEntries {
		view.NextCursor = encodeCursor(strconv.Itoa(end))
	}
	etag, cache := etagFor(pin.Generation, fixed, "tree", parts...)
	return api.GetTree200JSONResponse{Body: view, Headers: api.GetTree200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

func (s *Server) GetBlob(ctx context.Context, req api.GetBlobRequestObject) (api.GetBlobResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	if err := checkPath(p.Path); err != nil {
		return nil, err
	}
	fixed := immutable(p.Ref)
	if etag, ok, err := s.notModified(ctx, r.ID, p.IfNoneMatch, fixed, "blob", p.Ref, p.Path); err != nil || ok {
		return api.GetBlob304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	view, pin, err := s.git.BlobView(ctx, r.ID, p.Ref, p.Path)
	if err != nil {
		return nil, err
	}
	etag, cache := etagFor(pin.Generation, fixed, "blob", p.Ref, p.Path)
	return api.GetBlob200JSONResponse{Body: view, Headers: api.GetBlob200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

func (s *Server) GetRawBlob(ctx context.Context, req api.GetRawBlobRequestObject) (api.GetRawBlobResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	if err := checkPath(p.Path); err != nil {
		return nil, err
	}
	fixed := immutable(p.Ref)
	if etag, ok, err := s.notModified(ctx, r.ID, p.IfNoneMatch, fixed, "raw", p.Ref, p.Path); err != nil || ok {
		return api.GetRawBlob304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	body, size, pin, err := s.git.RawBlob(ctx, r.ID, p.Ref, p.Path)
	if err != nil {
		return nil, err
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
	if etag, ok, err := s.notModified(ctx, r.ID, req.Params.IfNoneMatch, true, "commit", req.Sha); err != nil || ok {
		return api.GetCommit304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	view, _, err := s.git.CommitView(ctx, r.ID, req.Sha)
	if err != nil {
		return nil, err
	}
	etag, cache := etagFor(0, true, "commit", req.Sha)
	return api.GetCommit200JSONResponse{Body: view, Headers: api.GetCommit200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

func (s *Server) CompareCommits(ctx context.Context, req api.CompareCommitsRequestObject) (api.CompareCommitsResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	parts := []string{p.Base, p.Head, strconv.FormatBool(p.ThreeDot), strconv.FormatBool(p.Mergeable)}
	fixed := immutable(p.Base, p.Head)
	if etag, ok, err := s.notModified(ctx, r.ID, p.IfNoneMatch, fixed, "compare", parts...); err != nil || ok {
		return api.CompareCommits304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	view, pin, err := s.git.CompareView(ctx, r.ID, p.Base, p.Head, p.ThreeDot, p.Mergeable)
	if err != nil {
		return nil, err
	}
	etag, cache := etagFor(pin.Generation, fixed, "compare", parts...)
	return api.CompareCommits200JSONResponse{Body: view, Headers: api.CompareCommits200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}

func (s *Server) ListCompareFiles(ctx context.Context, req api.ListCompareFilesRequestObject) (api.ListCompareFilesResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	offset, err := pageOf(p.Cursor)
	if err != nil {
		return nil, err
	}
	parts := []string{p.BaseId, p.HeadId, p.Cursor, strconv.Itoa(limitOr(p.Limit))}
	if etag, ok, err := s.notModified(ctx, r.ID, p.IfNoneMatch, true, "compare-files", parts...); err != nil || ok {
		return api.ListCompareFiles304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	files, total, _, err := s.git.CompareFiles(ctx, r.ID, p.BaseId, p.HeadId, offset, limitOr(p.Limit))
	if err != nil {
		return nil, err
	}
	page := api.FileDiffPage{BaseId: p.BaseId, HeadId: p.HeadId, Files: files}
	if end := offset + len(files); end < total {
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
	parts := []string{p.Ref, p.Path, strconv.Itoa(from), strconv.Itoa(to)}
	fixed := immutable(p.Ref)
	if etag, ok, err := s.notModified(ctx, r.ID, p.IfNoneMatch, fixed, "blame", parts...); err != nil || ok {
		return api.GetBlame304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	view, pin, err := s.git.Blame(ctx, r.ID, p.Ref, p.Path, from, to)
	if err != nil {
		return nil, err
	}
	etag, cache := etagFor(pin.Generation, fixed, "blame", parts...)
	return api.GetBlame200JSONResponse{Body: view, Headers: api.GetBlame200ResponseHeaders{ETag: etag, CacheControl: cache}}, nil
}
