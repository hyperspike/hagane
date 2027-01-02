package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Releases (00110, docs/design/daily-use.md §3): a tag with a title, notes
// and files. A draft is seen, by row security, only by those who can write
// releases; publishing it makes its tag, if the repo has none.

const (
	maxReleaseAsset  = 2 << 30
	maxReleaseAssets = 200
	// DefaultReleaseQuota is what a repo's release files may take.
	DefaultReleaseQuota = 20 << 30
	releasesWrite       = "repo.releases.write"
	// notesCommits is how many commits a first release's notes read.
	notesCommits = 1000
	// notesReleases is how many earlier releases are tried for the one
	// before this.
	notesReleases = 5
	// eventBody and eventAssets are how much of a release an event has:
	// bytes of its notes, and files.
	eventBody   = 10000
	eventAssets = 50
)

// releasesAPI are rs as the API has them, with their files.
func (s *Server) releasesAPI(ctx context.Context, sc scope, rs []db.Release) ([]api.Release, error) {
	out := make([]api.Release, len(rs))
	if len(rs) == 0 {
		return out, nil
	}
	latest, err := q(ctx).LatestRelease(ctx, sc.rid)
	if err != nil && !store.NotFound(err) {
		return nil, internalError(err)
	}
	ids := make([]uuid.UUID, len(rs))
	who := idSet{}
	for i, r := range rs {
		ids[i] = r.ID
		who.add(&r.AuthorID)
	}
	assets, err := q(ctx).ReleaseAssets(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	for _, a := range assets {
		who.add(&a.UploaderID)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	// Download counts (00268): a file's by its name, the source's together.
	counts, err := q(ctx).ReleaseDownloads(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	files, source := map[uuid.UUID]map[string]int64{}, map[uuid.UUID]int64{}
	for _, c := range counts {
		if c.Archive {
			source[c.ReleaseID] += c.Count
			continue
		}
		if files[c.ReleaseID] == nil {
			files[c.ReleaseID] = map[string]int64{}
		}
		files[c.ReleaseID][c.What] += c.Count
	}
	of := map[uuid.UUID][]api.ReleaseAsset{}
	for _, a := range assets {
		x := assetAPI(a, by)
		x.DownloadCount = files[a.ReleaseID][a.Name]
		of[a.ReleaseID] = append(of[a.ReleaseID], x)
	}
	for i, r := range rs {
		out[i] = api.Release{Id: r.ID, Tag: r.Tag, Target: r.Target, Title: r.Title, Body: r.Body, Draft: r.Draft, Prerelease: r.Prerelease,
			Latest: r.ID == latest.ID, CanBeLatest: r.Latest, Author: refOf(by, &r.AuthorID), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
			Assets: of[r.ID], SourceDownloads: source[r.ID]}
		if out[i].Assets == nil {
			out[i].Assets = []api.ReleaseAsset{}
		}
		if r.CommitSha != nil {
			out[i].CommitId = *r.CommitSha
		}
		if r.PublishedAt != nil {
			out[i].PublishedAt = *r.PublishedAt
		}
	}
	return out, nil
}

func assetAPI(a db.ReleaseAsset, by map[uuid.UUID]api.PrincipalRef) api.ReleaseAsset {
	return api.ReleaseAsset{Id: a.ID, Name: a.Name, Size: a.Size, Sha256: a.Sha256, CreatedAt: a.CreatedAt, Uploader: refOf(by, &a.UploaderID)}
}

func (s *Server) releaseAPI(ctx context.Context, sc scope, r db.Release, err error) (api.Release, error) {
	if store.NotFound(err) {
		return api.Release{}, problem(http.StatusNotFound, "not_found", "The repository has no such release.")
	}
	if err != nil {
		return api.Release{}, internalError(err)
	}
	rs, err := s.releasesAPI(ctx, sc, []db.Release{r})
	if err != nil {
		return api.Release{}, err
	}
	return rs[0], nil
}

func (s *Server) ListReleases(ctx context.Context, req api.ListReleasesRequestObject) (api.ListReleasesResponseObject, error) {
	sc := s.issueScope(ctx)
	off, err := pageOffset(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListReleases(ctx, db.ListReleasesParams{RepoID: sc.rid, Off: int32(off), Lim: int32(lim + 1)}) // #nosec G115 -- pageOffset keeps off under MaxInt32 less a page; lim is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	var page api.ReleasePage
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(off+lim))
	}
	if page.Items, err = s.releasesAPI(ctx, sc, rows); err != nil {
		return nil, err
	}
	return api.ListReleases200JSONResponse(page), nil
}

func (s *Server) GetRelease(ctx context.Context, req api.GetReleaseRequestObject) (api.GetReleaseResponseObject, error) {
	sc := s.issueScope(ctx)
	r, err := q(ctx).GetRelease(ctx, db.GetReleaseParams{RepoID: sc.rid, ID: req.ReleaseId})
	out, err := s.releaseAPI(ctx, sc, r, err)
	if err != nil {
		return nil, err
	}
	return api.GetRelease200JSONResponse(out), nil
}

func (s *Server) GetReleaseByTag(ctx context.Context, req api.GetReleaseByTagRequestObject) (api.GetReleaseByTagResponseObject, error) {
	sc := s.issueScope(ctx)
	r, err := q(ctx).GetReleaseByTag(ctx, db.GetReleaseByTagParams{RepoID: sc.rid, Tag: req.Tag})
	out, err := s.releaseAPI(ctx, sc, r, err)
	if err != nil {
		return nil, err
	}
	return api.GetReleaseByTag200JSONResponse(out), nil
}

func (s *Server) GetLatestRelease(ctx context.Context, _ api.GetLatestReleaseRequestObject) (api.GetLatestReleaseResponseObject, error) {
	sc := s.issueScope(ctx)
	r, err := q(ctx).LatestRelease(ctx, sc.rid)
	out, err := s.releaseAPI(ctx, sc, r, err)
	if err != nil {
		return nil, err
	}
	return api.GetLatestRelease200JSONResponse(out), nil
}

// targetCommit is where target, a branch, a full commit id or "" for the
// default branch, is.
func (s *Server) targetCommit(ctx context.Context, r *repoRow, target string) (string, error) {
	branch := target
	if branch == "" {
		branch = r.DefaultBranch
	}
	at, ok, err := s.git.Branch(ctx, r.key(), branch)
	if err == nil && !ok && commitID.MatchString(target) {
		at, ok, err = s.git.ResolveCommit(ctx, r.key(), target)
	}
	if err != nil {
		return "", gitError(err)
	}
	if !ok {
		return "", problem(http.StatusBadRequest, "no_such_ref", "target must be a branch or a full commit id: there's no "+branch+".")
	}
	return at, nil
}

// releaseCommit is the commit tag is at, or is to be made at (make).
func (s *Server) releaseCommit(ctx context.Context, sc scope, tag, target, operation string) (at string, make bool, err error) {
	ref := "refs/tags/" + tag
	at, ok, err := s.git.ResolveCommit(ctx, sc.repo.key(), ref)
	if err != nil {
		return "", false, gitError(err)
	}
	if ok {
		return at, false, nil
	}
	if at, err = s.targetCommit(ctx, sc.repo, target); err != nil {
		return "", false, err
	}
	if !sc.has("repo.branches.write") {
		return "", false, problem(http.StatusForbidden, "forbidden", "There's no tag "+tag+", and making one needs repo.branches.write.")
	}
	return at, true, s.checkRules(ctx, sc.repo, ref, rules.Create, operation)
}

// makeTag makes a published release's tag. It's the last thing a request
// does: git isn't undone with the transaction.
func (s *Server) makeTag(ctx context.Context, sc scope, tag, at string) error {
	err := s.git.UpdateRefs(ctx, sc.repo.key(), RefUpdate{Name: "refs/tags/" + tag, New: at, Full: true})
	if errors.Is(err, ErrRefConflict) {
		return problem(http.StatusConflict, "tag_exists", "The tag "+tag+" was made meanwhile; publish again to release it.")
	}
	if err != nil {
		return gitError(err)
	}
	return nil
}

// releaseWriteError is err from writing a release or its files.
func releaseWriteError(err error) error {
	var pg *pgconn.PgError
	switch {
	case store.IsUniqueViolation(err, "releases_repo_id_tag_key"):
		return problem(http.StatusConflict, "exists", "The tag has a release, or a draft of one.")
	case store.IsUniqueViolation(err, "release_assets_release_id_name_key"):
		return problem(http.StatusConflict, "exists", "The release has a file of that name; delete it first.")
	case errors.As(err, &pg) && pg.Code == "HGHLD":
		return problem(http.StatusConflict, "held", "A legal hold covers the repository, so its releases are kept.")
	}
	return internalError(err)
}

func badTag() error { return invalid("tag", "not a valid git tag name") }

func releaseAudited(ctx context.Context, r api.Release) {
	st := stateFrom(ctx)
	st.resource, st.detail = "release:"+r.Id.String(), map[string]any{"tag": r.Tag, "draft": r.Draft, "commit": r.CommitId}
}

// releaseEvent queues a release.* event. A webhook gets the start of long
// notes and the first files of many: an event stays small.
func releaseEvent(ctx context.Context, typ string, r api.Release) {
	r.Body = clip(r.Body, eventBody)
	r.Assets = r.Assets[:min(len(r.Assets), eventAssets)]
	emit(ctx, typ, "repo.contents.read", map[string]any{"release": r})
}

func (s *Server) CreateRelease(ctx context.Context, req api.CreateReleaseRequestObject) (api.CreateReleaseResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	b := req.Body
	if !validBranch(b.Tag) {
		return nil, badTag()
	}
	actor, _ := sc.actor()
	now := s.now()
	arg := db.CreateReleaseParams{RepoID: sc.rid, Tag: b.Tag, Target: b.Target, Title: strings.TrimSpace(b.Title), Body: b.Body, Draft: b.Draft,
		Prerelease: b.Prerelease, Latest: b.CanBeLatest == nil || *b.CanBeLatest, AuthorID: *actor, At: now}
	var at string
	var fresh bool
	if !b.Draft {
		var err error
		if at, fresh, err = s.releaseCommit(ctx, sc, b.Tag, b.Target, "createRelease"); err != nil {
			return nil, err
		}
		arg.CommitSha, arg.PublishedAt = &at, &now
	}
	r, err := q(ctx).CreateRelease(ctx, arg)
	if err != nil {
		return nil, releaseWriteError(err)
	}
	out, err := s.releaseAPI(ctx, sc, r, nil)
	if err != nil {
		return nil, err
	}
	releaseAudited(ctx, out)
	if !b.Draft {
		releaseEvent(ctx, "release.published", out)
	}
	if fresh {
		if err := s.makeTag(ctx, sc, b.Tag, at); err != nil {
			return nil, err
		}
	}
	return api.CreateRelease201JSONResponse(out), nil
}

func (s *Server) UpdateRelease(ctx context.Context, req api.UpdateReleaseRequestObject) (api.UpdateReleaseResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	r, err := q(ctx).LockRelease(ctx, db.LockReleaseParams{RepoID: sc.rid, ID: req.ReleaseId})
	if _, err := s.releaseAPI(ctx, sc, r, err); err != nil {
		return nil, err
	}
	b, now := req.Body, s.now()
	arg := db.UpdateReleaseParams{ID: r.ID, RepoID: sc.rid, Tag: r.Tag, Target: r.Target, Title: r.Title, Body: r.Body, Draft: r.Draft,
		Prerelease: r.Prerelease, Latest: r.Latest, CommitSha: r.CommitSha, PublishedAt: r.PublishedAt, At: now}
	if !r.Draft && (b.Tag != nil && *b.Tag != r.Tag || b.Target != nil && *b.Target != r.Target || b.Draft != nil && *b.Draft) {
		return nil, problem(http.StatusConflict, "published", "The release is published: it keeps its tag, and can't be a draft again.")
	}
	if b.Tag != nil {
		if arg.Tag = *b.Tag; !validBranch(arg.Tag) {
			return nil, badTag()
		}
	}
	if b.Target != nil {
		arg.Target = *b.Target
	}
	if b.Title != nil {
		arg.Title = strings.TrimSpace(*b.Title)
	}
	if b.Body != nil {
		arg.Body = *b.Body
	}
	if b.Prerelease != nil {
		arg.Prerelease = *b.Prerelease
	}
	if b.CanBeLatest != nil {
		arg.Latest = *b.CanBeLatest
	}
	var at string
	var fresh bool
	publish := r.Draft && b.Draft != nil && !*b.Draft
	if publish {
		if at, fresh, err = s.releaseCommit(ctx, sc, arg.Tag, arg.Target, "updateRelease"); err != nil {
			return nil, err
		}
		arg.Draft, arg.CommitSha, arg.PublishedAt = false, &at, &now
	}
	if r, err = q(ctx).UpdateRelease(ctx, arg); err != nil {
		return nil, releaseWriteError(err)
	}
	out, err := s.releaseAPI(ctx, sc, r, nil)
	if err != nil {
		return nil, err
	}
	releaseAudited(ctx, out)
	switch {
	case publish:
		releaseEvent(ctx, "release.published", out)
	case !r.Draft:
		releaseEvent(ctx, "release.edited", out)
	}
	if fresh {
		if err := s.makeTag(ctx, sc, arg.Tag, at); err != nil {
			return nil, err
		}
	}
	return api.UpdateRelease200JSONResponse(out), nil
}

func (s *Server) DeleteRelease(ctx context.Context, req api.DeleteReleaseRequestObject) (api.DeleteReleaseResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	r, err := q(ctx).LockRelease(ctx, db.LockReleaseParams{RepoID: sc.rid, ID: req.ReleaseId})
	was, err := s.releaseAPI(ctx, sc, r, err)
	if err != nil {
		return nil, err
	}
	// Its files' blobs go through blob_garbage, once this commits.
	if _, err := q(ctx).DeleteRelease(ctx, db.DeleteReleaseParams{ID: r.ID, RepoID: sc.rid}); err != nil {
		return nil, releaseWriteError(err)
	}
	releaseAudited(ctx, was)
	if !was.Draft {
		releaseEvent(ctx, "release.deleted", was)
	}
	return api.DeleteRelease204Response{}, nil
}

// --- files ---

var uploadPath = regexp.MustCompile(`^/api/(v1|ui)/repos/[^/]+/[^/]+/releases/[^/]+/assets$`)

// isUpload says r's body is a release file, which spoolUploads reads.
func isUpload(r *http.Request) bool {
	return r.Method == http.MethodPost && uploadPath.MatchString(r.URL.EscapedPath())
}

// spooled is an uploaded file in the blob store, not yet in the database.
type spooled struct {
	io.Reader
	id   uuid.UUID
	key  string
	size int64
	sum  string
}

// spoolUploads takes a release file's bytes before the request's
// transaction, which would otherwise be open for as long as they take to
// arrive. Whether the caller may send them is checked first, in a
// transaction of its own, and again by the request.
func (s *Server) spoolUploads(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
	if operationID != "CreateReleaseAsset" {
		return f
	}
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		in, ok := req.(api.CreateReleaseAssetRequestObject)
		if !ok {
			return nil, internalError(fmt.Errorf("a release file's request is a %T", req))
		}
		var repo uuid.UUID
		check := func(ctx context.Context, _ http.ResponseWriter, _ *http.Request, _ any) (any, error) {
			_, _, err := s.uploadable(ctx, in, max(r.ContentLength, 0))
			repo = uuid.MustParse(s.repoFrom(ctx).ID)
			return nil, err
		}
		if _, err := s.txMiddleware(s.authorize(check, operationID), operationID)(ctx, w, r, req); err != nil {
			return nil, err
		}
		tmp, err := os.CreateTemp("", "hagane-release-*")
		if err != nil {
			return nil, internalError(err)
		}
		defer func() {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}()
		sum := sha256.New()
		n, err := io.Copy(io.MultiWriter(tmp, sum), io.LimitReader(in.Body, maxReleaseAsset+1))
		switch {
		case err != nil:
			return nil, problem(http.StatusBadRequest, "invalid_request", "The file didn't arrive whole.")
		case n > maxReleaseAsset:
			return nil, tooLargeAsset()
		}
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return nil, internalError(err)
		}
		up := &spooled{id: uuid.New(), size: n, sum: hex.EncodeToString(sum.Sum(nil))}
		up.key = "releases/" + repo.String() + "/" + up.id.String()
		drop := func() {
			if derr := s.blobs.Delete(context.WithoutCancel(ctx), up.key); derr != nil {
				slog.WarnContext(ctx, "server: a refused release file's blob", "key", up.key, "err", derr)
			}
		}
		if err := s.blobs.Put(ctx, up.key, tmp, n); err != nil {
			drop()
			return nil, internalError(err)
		}
		in.Body = up
		resp, err := f(ctx, w, r, in)
		if err != nil {
			drop()
		}
		return resp, err
	}
}

func tooLargeAsset() error {
	return problem(http.StatusBadRequest, "file_too_large", "The file is over "+strconv.Itoa(maxReleaseAsset>>30)+" GiB.")
}

// uploadable is the release the request adds a file of size bytes to, and
// the file's name, when it may.
func (s *Server) uploadable(ctx context.Context, req api.CreateReleaseAssetRequestObject, size int64) (db.Release, string, error) {
	sc := s.issueScope(ctx)
	fail := func(err error) (db.Release, string, error) { return db.Release{}, "", err }
	if err := sc.writable(); err != nil {
		return fail(err)
	}
	if s.blobs == nil {
		return fail(problem(http.StatusServiceUnavailable, "not_configured", "Release files aren't kept on this forge."))
	}
	r, err := q(ctx).LockRelease(ctx, db.LockReleaseParams{RepoID: sc.rid, ID: req.ReleaseId})
	was, err := s.releaseAPI(ctx, sc, r, err)
	if err != nil {
		return fail(err)
	}
	if sc.p.Kind == "agent" && !r.Draft {
		return fail(problem(http.StatusForbidden, "forbidden", "An agent can add files only to a draft."))
	}
	name := fileName(req.Params.Name)
	if name == "" || name == "." || name == ".." {
		return fail(invalid("name", "not a file name"))
	}
	if size > maxReleaseAsset {
		return fail(tooLargeAsset())
	}
	if len(was.Assets) >= maxReleaseAssets {
		return fail(problem(http.StatusConflict, "too_many_files", "A release has at most "+strconv.Itoa(maxReleaseAssets)+" files."))
	}
	for _, a := range was.Assets {
		if a.Name == name {
			return fail(problem(http.StatusConflict, "exists", "The release has a file of that name; delete it first."))
		}
	}
	used, err := q(ctx).ReleaseBytes(ctx, sc.rid)
	if err != nil {
		return fail(internalError(err))
	}
	if used+size > s.releaseQuota {
		return fail(problem(http.StatusConflict, "quota", "The repository's release files are full."))
	}
	if err := s.repoStorageFull(ctx, sc.rid, size); err != nil {
		return fail(err)
	}
	return r, name, nil
}

func (s *Server) CreateReleaseAsset(ctx context.Context, req api.CreateReleaseAssetRequestObject) (api.CreateReleaseAssetResponseObject, error) {
	up, ok := req.Body.(*spooled)
	if !ok {
		return nil, internalError(errors.New("a release file wasn't spooled"))
	}
	r, name, err := s.uploadable(ctx, req, up.size)
	if err != nil {
		return nil, err
	}
	actor, _ := s.issueScope(ctx).actor()
	a, err := q(ctx).CreateReleaseAsset(ctx, db.CreateReleaseAssetParams{ID: up.id, ReleaseID: r.ID, RepoID: r.RepoID, UploaderID: *actor,
		Name: name, Size: up.size, Sha256: up.sum, BlobKey: up.key, At: s.now()})
	if err != nil {
		return nil, releaseWriteError(err)
	}
	by, err := refs(ctx, []uuid.UUID{*actor})
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "release:" + r.ID.String()
	st.detail = map[string]any{"tag": r.Tag, "file": name, "size": up.size, "sha256": up.sum}
	return api.CreateReleaseAsset201JSONResponse(assetAPI(a, by)), nil
}

func (s *Server) DeleteReleaseAsset(ctx context.Context, req api.DeleteReleaseAssetRequestObject) (api.DeleteReleaseAssetResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	name, err := q(ctx).DeleteReleaseAsset(ctx, db.DeleteReleaseAssetParams{ID: req.AssetId, ReleaseID: req.ReleaseId, RepoID: sc.rid})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, releaseWriteError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "release:"+req.ReleaseId.String(), map[string]any{"file": name}
	return api.DeleteReleaseAsset204Response{}, nil
}

func (s *Server) DownloadReleaseAsset(ctx context.Context, req api.DownloadReleaseAssetRequestObject) (api.DownloadReleaseAssetResponseObject, error) {
	if s.blobs == nil {
		return nil, problem(http.StatusServiceUnavailable, "not_configured", "Release files aren't kept on this forge.")
	}
	a, err := q(ctx).ReleaseAssetByName(ctx, db.ReleaseAssetByNameParams{RepoID: uuid.MustParse(s.repoFrom(ctx).ID), Tag: req.Tag, Name: req.Name})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	etag := `"` + a.Sha256 + `"`
	if etagMatches(req.Params.IfNoneMatch, etag) {
		return api.DownloadReleaseAsset304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, nil
	}
	body, err := s.blobs.Get(context.WithoutCancel(ctx), a.BlobKey)
	if errors.Is(err, blobstore.ErrNotFound) {
		slog.ErrorContext(ctx, "server: a release file's blob is gone", "key", a.BlobKey)
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	if err := s.checkedSignal(ctx, nil, signals.ArchiveDownload, s.repoFrom(ctx), map[string]any{"kind": "release_asset", "tag": req.Tag,
		"name": req.Name, "bytes": a.Size, "sha256": a.Sha256}); err != nil {
		_ = body.Close()
		return nil, err
	}
	s.countDownload(ctx, false, req.Tag, req.Name)
	return releaseBody{api.DownloadReleaseAsset200ApplicationoctetStreamResponse{Body: body, ContentLength: a.Size}, a}, nil
}

// releaseBody serves a release file, always as a download.
type releaseBody struct {
	api.DownloadReleaseAsset200ApplicationoctetStreamResponse
	a db.ReleaseAsset
}

func (b releaseBody) VisitDownloadReleaseAssetResponse(w http.ResponseWriter) error {
	if c, ok := b.Body.(io.Closer); ok {
		defer c.Close()
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(b.ContentLength, 10))
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(b.a.Name))
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-cache") // a file can be replaced, and access can end
	h.Set("ETag", `"`+b.a.Sha256+`"`)
	if sum, err := hex.DecodeString(b.a.Sha256); err == nil {
		h.Set("Repr-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(sum)+":")
	}
	w.WriteHeader(http.StatusOK)
	_, err := io.Copy(w, b.Body)
	return err
}

// --- notes ---

func (s *Server) GenerateReleaseNotes(ctx context.Context, req api.GenerateReleaseNotesRequestObject) (api.GenerateReleaseNotesResponseObject, error) {
	sc, p := s.issueScope(ctx), req.Params
	if !validBranch(p.Tag) {
		return nil, badTag()
	}
	key := sc.repo.key()
	head, ok, err := s.git.ResolveCommit(ctx, key, "refs/tags/"+p.Tag)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		if head, err = s.targetCommit(ctx, sc.repo, p.Target); err != nil {
			return nil, err
		}
	}
	out := api.ReleaseNotes{Title: p.Tag}
	var shas []string
	from := func(tag, base string) (bool, error) {
		v, _, err := s.git.CompareView(ctx, key, base, head, true, false)
		if err != nil {
			return false, gitError(err)
		}
		if tag != p.Since && v.Behind > 0 {
			return false, nil // not an earlier release on this line
		}
		for _, c := range v.Commits {
			shas = append(shas, c.Id)
		}
		out.Since, out.Truncated = tag, v.CommitsTruncated
		return true, nil
	}
	if p.Since != "" {
		base, ok, err := s.git.ResolveCommit(ctx, key, "refs/tags/"+p.Since)
		if err != nil {
			return nil, gitError(err)
		}
		if !ok {
			return nil, problem(http.StatusBadRequest, "no_such_ref", "There's no tag "+p.Since+".")
		}
		if _, err := from(p.Since, base); err != nil {
			return nil, err
		}
	} else {
		rows, err := q(ctx).ListReleases(ctx, db.ListReleasesParams{RepoID: sc.rid, Lim: 100})
		if err != nil {
			return nil, internalError(err)
		}
		tried := 0
		for _, r := range rows {
			if r.CommitSha == nil || r.Tag == p.Tag || *r.CommitSha == head {
				continue
			}
			if tried++; tried > notesReleases {
				break
			}
			// A tag's commit can be gone, when the tag was deleted.
			at, ok, err := s.git.ResolveCommit(ctx, key, *r.CommitSha)
			if err != nil {
				return nil, gitError(err)
			}
			if !ok {
				continue
			}
			if done, err := from(r.Tag, at); err != nil {
				return nil, err
			} else if done {
				break
			}
		}
	}
	if out.Since == "" {
		token := ""
		for {
			cs, next, _, err := s.git.ListCommits(ctx, key, head, "", token, 100)
			if err != nil {
				return nil, gitError(err)
			}
			for _, c := range cs {
				shas = append(shas, c.Id)
			}
			if token = next; token == "" {
				break
			}
			if len(shas) >= notesCommits {
				out.Truncated = true
				break
			}
		}
	}
	pulls, err := q(ctx).PullsMergedAs(ctx, db.PullsMergedAsParams{RepoID: sc.rid, Shas: shas})
	if err != nil {
		return nil, internalError(err)
	}
	who := idSet{}
	for _, r := range pulls {
		who.add(r.AuthorID)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	var b strings.Builder
	if len(pulls) > 0 {
		b.WriteString("## What's changed\n\n")
	}
	for _, r := range pulls {
		b.WriteString("- " + markdownEscaper.Replace(r.Title))
		if a := refOf(by, r.AuthorID); a.Login != "" && a.Login != ghost.Login {
			b.WriteString(" by @" + a.Login)
		}
		b.WriteString(" in #" + strconv.FormatInt(r.Number, 10) + "\n")
	}
	at := s.baseURL + "/" + url.PathEscape(sc.repo.Owner) + "/" + url.PathEscape(sc.repo.Name)
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	if out.Since != "" {
		b.WriteString("**All changes:** [" + markdownEscaper.Replace(out.Since+"..."+p.Tag) + "](" + at + "/compare?" +
			url.Values{"base": {out.Since}, "head": {p.Tag}}.Encode() + ")\n")
	} else {
		b.WriteString("**All changes:** [" + markdownEscaper.Replace(p.Tag) + "](" + at + "/commits/" + url.PathEscape(p.Tag) + ")\n")
	}
	out.Body, out.Pulls = b.String(), len(pulls)
	return api.GenerateReleaseNotes200JSONResponse(out), nil
}

// releaseTrigger is a published release for Actions: on: release runs at
// its tag's commit, once.
func releaseTrigger(r api.Release) trigger {
	kind := "released"
	if r.Prerelease {
		kind = "prereleased"
	}
	name := r.Title
	if name == "" {
		name = r.Tag
	}
	return trigger{event: "release", action: "published", types: []string{"created", kind}, ref: "refs/tags/" + r.Tag, sha: r.CommitId,
		nonce: r.Id.String(), payload: map[string]any{"action": "published", "release": map[string]any{"id": r.Id.String(), "tag_name": r.Tag,
			"name": name, "body": r.Body, "draft": false, "prerelease": r.Prerelease, "target_commitish": r.Target,
			"created_at": r.CreatedAt, "published_at": r.PublishedAt, "author": map[string]any{"login": r.Author.Login}}}}
}
