package actions

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The cache (docs/design/s4-actions.md §8.1, 00071): @actions/cache's v1
// REST API, which both runners' own cache servers speak, served under
// Prefix, so a runner's ACTIONS_CACHE_URL is CacheURL. Hagane serves it,
// not the runner, so the trust table decides what a job may restore: a
// run writes only at its own ref and tier, and no trusted run restores an
// isolated one's (a fork's, an untrusted poster's or an agent's) entry.
//
// Requests carry the task's runtime token. An entry is downloaded at a
// signed URL keyed by the token's hash, as artifacts are, so it ends with
// the task: the client sends no token there.

const (
	// cacheAPI is the API's path under Prefix.
	cacheAPI = "/_apis/artifactcache/"
	// DefaultCacheQuota is a repo's cache bytes, by default (GitHub's).
	DefaultCacheQuota = 10 << 30
	// CacheUnused is how long an entry no run restores is kept.
	CacheUnused = 7 * 24 * time.Hour
	// maxCacheChunk is the most one uploaded chunk takes: @actions/cache's
	// are 32 MiB, and CACHE_UPLOAD_CHUNK_SIZE takes them to 128 MiB.
	maxCacheChunk = 128 << 20
	// maxCacheKeys is the most keys one lookup tries (GitHub's 10).
	maxCacheKeys = 10
)

// CacheURL is the ACTIONS_CACHE_URL that points jobs at Hagane's cache,
// for a Hagane at base: the client appends _apis/artifactcache/.
func CacheURL(base string) string { return strings.TrimSuffix(base, "/") + Prefix + "/" }

// cacheRoutes adds the cache's routes to mux (under Prefix, stripped).
func (s *Service) cacheRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+cacheAPI+"cache", s.cacheAuthed(s.cacheFind))
	mux.HandleFunc("POST "+cacheAPI+"caches", s.cacheAuthed(s.cacheReserve))
	mux.HandleFunc("PATCH "+cacheAPI+"caches/{id}", s.cacheAuthed(s.cacheUpload))
	mux.HandleFunc("POST "+cacheAPI+"caches/{id}", s.cacheAuthed(s.cacheCommit))
	mux.HandleFunc("GET "+cacheAPI+"archives/{id}", s.cacheDownload) // and HEAD
}

// cacheError is the error body: the runners' cache servers' error, and
// GitHub's message, which the clients report. A 409 has GitHub's typeKey
// too: go-actions-cache (BuildKit's type=gha) takes a save that finds its
// key made already as done only by it, and fails the build otherwise.
func cacheError(w http.ResponseWriter, status int, msg string) {
	body := map[string]string{"error": msg, "message": msg}
	if status == http.StatusConflict {
		body["typeKey"] = "ArtifactCacheItemAlreadyExistsException"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// cacheJSON writes v, its URLs' & as they are, as the runners' servers do.
func cacheJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func (s *Service) cacheInternal(w http.ResponseWriter, r *http.Request, what string, err error) {
	slog.ErrorContext(r.Context(), "actions: cache: "+what, "err", err)
	cacheError(w, http.StatusInternalServerError, "internal error")
}

// cacheAuthed serves h for the running task the request's runtime token
// names.
func (s *Service) cacheAuthed(h func(http.ResponseWriter, *http.Request, runtimeTask)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.blobs == nil {
			cacheError(w, http.StatusServiceUnavailable, "the cache isn't set up on this forge")
			return
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || tok == "" {
			cacheError(w, http.StatusUnauthorized, "no runtime token")
			return
		}
		t, ok, err := s.runtimeBy(r.Context(), Hash(tok), 0)
		if err != nil {
			s.cacheInternal(w, r, "a runtime token", err)
			return
		}
		if !ok {
			cacheError(w, http.StatusUnauthorized, "not a running task's runtime token")
			return
		}
		h(w, r, t)
	}
}

// cacheFind looks up keys (comma-separated, the first the primary) at
// version: the entry, or 204.
func (s *Service) cacheFind(w http.ResponseWriter, r *http.Request, t runtimeTask) {
	q := r.URL.Query()
	var keys []string
	for k := range strings.SplitSeq(q.Get("keys"), ",") {
		if k = strings.TrimSpace(k); k != "" {
			keys = append(keys, k)
		}
	}
	version := q.Get("version")
	if len(keys) == 0 || len(keys) > maxCacheKeys || version == "" {
		cacheError(w, http.StatusBadRequest, "keys (at most 10) and version are needed")
		return
	}
	rows, err := s.q().ActionsCacheFind(r.Context(), db.ActionsCacheFindParams{Task: t.TaskID, Keys: keys, Version: version, Now: s.now()})
	if err != nil {
		s.cacheInternal(w, r, "a lookup", err)
		return
	}
	if len(rows) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	c := rows[0]
	cacheJSON(w, http.StatusOK, map[string]any{"cacheKey": c.Key, "scope": "", "archiveLocation": s.cacheURL(t, c.ID, s.now())})
}

// cacheReserve reserves a key and version at the task's ref and tier.
func (s *Service) cacheReserve(w http.ResponseWriter, r *http.Request, t runtimeTask) {
	var req struct {
		Key       string `json:"key"`
		Version   string `json:"version"`
		CacheSize *int64 `json:"cacheSize"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.Key == "" || req.Version == "" ||
		len(req.Key) > 512 || len(req.Version) > 512 || req.CacheSize != nil && *req.CacheSize < 0 {
		cacheError(w, http.StatusBadRequest, "a key and version are needed")
		return
	}
	var size int64
	if req.CacheSize != nil {
		size = *req.CacheSize
	}
	if full, err := s.orgFull(r.Context(), t.OrgID, size); err != nil {
		s.cacheInternal(w, r, "the org's storage", err)
		return
	} else if full != "" {
		cacheError(w, http.StatusRequestEntityTooLarge, full)
		return
	}
	res, err := s.q().ActionsCacheReserve(r.Context(), db.ActionsCacheReserveParams{Task: t.TaskID, Key: req.Key, Version: req.Version,
		Size: size, Quota: s.cacheQuota, Now: s.now()})
	switch {
	case err != nil:
		s.cacheInternal(w, r, "a reservation", err)
	case res.Problem == "exists":
		// The client takes it as another job making the entry, and
		// skips its save.
		cacheError(w, http.StatusConflict, "the cache entry "+req.Key+" already exists, or is being made")
	case res.Problem == "too_big":
		cacheError(w, http.StatusRequestEntityTooLarge, "the entry is larger than the repository's cache quota")
	case res.Problem != "":
		cacheError(w, http.StatusUnauthorized, "not a running task's runtime token")
	default:
		cacheJSON(w, http.StatusOK, map[string]int64{"cacheId": res.ID})
	}
}

// contentRange parses "bytes start-end/*" (or /total).
func contentRange(h string) (start, size int64, ok bool) {
	spec, ok := strings.CutPrefix(h, "bytes ")
	if !ok {
		return 0, 0, false
	}
	spec, _, _ = strings.Cut(spec, "/")
	a, b, ok := strings.Cut(spec, "-")
	if !ok {
		return 0, 0, false
	}
	start, err1 := strconv.ParseInt(a, 10, 64)
	end, err2 := strconv.ParseInt(b, 10, 64)
	if err1 != nil || err2 != nil || start < 0 || end < start {
		return 0, 0, false
	}
	return start, end - start + 1, true
}

// cacheUpload takes a chunk of a reserved entry at its Content-Range.
func (s *Service) cacheUpload(w http.ResponseWriter, r *http.Request, t runtimeTask) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		cacheError(w, http.StatusBadRequest, "not a cache id")
		return
	}
	start, size, ok := contentRange(r.Header.Get("Content-Range"))
	if !ok {
		cacheError(w, http.StatusBadRequest, "a chunk needs its Content-Range: bytes start-end/*")
		return
	}
	if size > maxCacheChunk {
		cacheError(w, http.StatusRequestEntityTooLarge, "a chunk is at most 128 MiB")
		return
	}
	if r.ContentLength >= 0 && r.ContentLength != size {
		cacheError(w, http.StatusBadRequest, "the chunk's Content-Length isn't its Content-Range's")
		return
	}
	ctx := r.Context()
	rnd := make([]byte, 8)
	_, _ = rand.Read(rnd)
	key := fmt.Sprintf("caches/%s/%d/%d-%s", t.RepoID, id, start, hex.EncodeToString(rnd))
	if err := s.blobs.Put(secrets.ForOrg(ctx, t.OrgID), key, r.Body, size); err != nil {
		slog.ErrorContext(ctx, "actions: cache: storing a chunk", "cache", id, "err", err)
		cacheError(w, http.StatusBadRequest, "the chunk wasn't stored: is its body its Content-Range?")
		return
	}
	problem, err := s.q().ActionsCacheChunk(ctx, db.ActionsCacheChunkParams{Task: t.TaskID, Cache: id, Start: start, Size: size,
		BlobKey: key, Quota: s.cacheQuota})
	if err != nil || problem != "" {
		s.dropBlobs(ctx, []string{key})
	}
	switch {
	case err != nil:
		s.cacheInternal(w, r, "recording a chunk", err)
	case problem == "range":
		cacheError(w, http.StatusRequestedRangeNotSatisfiable, "the chunk is past the entry's size")
	case problem == "quota":
		cacheError(w, http.StatusRequestEntityTooLarge, "the repository's uploads in progress are at its cache quota")
	case problem != "":
		cacheError(w, http.StatusNotFound, "no cache entry being uploaded by this task")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// cacheCommit commits a reserved entry, once its chunks cover it.
func (s *Service) cacheCommit(w http.ResponseWriter, r *http.Request, t runtimeTask) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		cacheError(w, http.StatusBadRequest, "not a cache id")
		return
	}
	var req struct {
		Size int64 `json:"size"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.Size <= 0 {
		cacheError(w, http.StatusBadRequest, "the entry's size is needed")
		return
	}
	// Committing evicts the repo's least recently used entries until
	// this one fits its quota.
	res, err := s.q().ActionsCacheCommit(r.Context(), db.ActionsCacheCommitParams{Task: t.TaskID, Cache: id, Size: req.Size,
		Quota: s.cacheQuota, Now: s.now()})
	switch {
	case err != nil:
		s.cacheInternal(w, r, "a commit", err)
	case res.Problem == "gaps":
		cacheError(w, http.StatusBadRequest, "the uploaded chunks don't cover the entry's size")
	case res.Problem != "":
		cacheError(w, http.StatusNotFound, "no cache entry being uploaded by this task")
	default:
		if res.Evicted > 0 {
			slog.InfoContext(r.Context(), "actions: cache: evicted for a commit", "repo", t.RepoID, "cache", id, "evicted", res.Evicted)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// cacheURL is a signed URL for entry id, good while t runs.
func (s *Service) cacheURL(t runtimeTask, id int64, now time.Time) string {
	exp := now.Add(ArtifactURLTTL).Unix()
	v := url.Values{
		"task":    {strconv.FormatInt(t.TaskID, 10)},
		"expires": {strconv.FormatInt(exp, 10)},
		"sig":     {base64.RawURLEncoding.EncodeToString(signature(t.Key, "DownloadCache", t.TaskID, id, exp))},
	}
	return s.url + Prefix + cacheAPI + "archives/" + strconv.FormatInt(id, 10) + "?" + v.Encode()
}

// cacheDownload serves an entry at a signed URL, with Range: the client
// downloads in parallel ranges.
func (s *Service) cacheDownload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id, err1 := strconv.ParseInt(r.PathValue("id"), 10, 64)
	task, err2 := strconv.ParseInt(q.Get("task"), 10, 64)
	exp, err3 := strconv.ParseInt(q.Get("expires"), 10, 64)
	sig, err4 := base64.RawURLEncoding.DecodeString(q.Get("sig"))
	if s.blobs == nil || errors.Join(err1, err2, err3, err4) != nil || id <= 0 || task <= 0 {
		http.Error(w, "not a signed URL", http.StatusForbidden)
		return
	}
	if s.now().Unix() > exp {
		http.Error(w, "the URL has expired", http.StatusForbidden)
		return
	}
	ctx := r.Context()
	t, ok, err := s.runtimeBy(ctx, nil, task)
	if err != nil {
		slog.ErrorContext(ctx, "actions: cache: a signed URL", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if !ok || !hmac.Equal(sig, signature(t.Key, "DownloadCache", task, id, exp)) {
		http.Error(w, "not a signed URL, or its task has ended", http.StatusForbidden)
		return
	}
	rows, err := s.q().ActionsCacheChunks(ctx, db.ActionsCacheChunksParams{Task: task, Cache: id})
	if err != nil {
		slog.ErrorContext(ctx, "actions: cache: an entry's chunks", "cache", id, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if len(rows) != 1 {
		http.Error(w, "no such cache entry", http.StatusNotFound)
		return
	}
	c := rows[0]
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	rs := &chunkReader{ctx: ctx, blobs: s.blobs, size: c.Size, starts: c.Starts, sizes: c.Sizes, keys: c.Keys}
	defer rs.Close()
	http.ServeContent(w, r, "", time.Time{}, rs)
}

// chunkReader reads an entry's chunks as one seekable stream, opening the
// chunk a read is in. A seek into a chunk's middle reads past its start.
type chunkReader struct {
	ctx    context.Context
	blobs  blobstore.Store
	size   int64
	starts []int64
	sizes  []int64
	keys   []string
	pos    int64
	// cur is the open chunk, at curPos in the entry; it ends at curEnd.
	cur            io.ReadCloser
	curPos, curEnd int64
}

func (c *chunkReader) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		off += c.pos
	case io.SeekEnd:
		off += c.size
	default:
		return 0, errors.New("cache: bad whence")
	}
	if off < 0 {
		return 0, errors.New("cache: negative position")
	}
	c.pos = off
	return off, nil
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if c.pos >= c.size {
		return 0, io.EOF
	}
	if c.cur == nil || c.curPos != c.pos {
		c.Close()
		i := 0
		for i < len(c.starts)-1 && c.starts[i+1] <= c.pos {
			i++
		}
		rc, err := c.blobs.Get(c.ctx, c.keys[i])
		if err != nil {
			return 0, err
		}
		if skip := c.pos - c.starts[i]; skip > 0 {
			if _, err := io.CopyN(io.Discard, rc, skip); err != nil {
				_ = rc.Close()
				return 0, err
			}
		}
		c.cur, c.curPos, c.curEnd = rc, c.pos, c.starts[i]+c.sizes[i]
	}
	n, err := c.cur.Read(p)
	c.pos += int64(n)
	c.curPos = c.pos
	if errors.Is(err, io.EOF) {
		c.Close()
		switch {
		case c.pos < c.curEnd:
			// A chunk's blob ended before its recorded size.
			err = io.ErrUnexpectedEOF
		case c.pos < c.size:
			err = nil // the chunk's end: the next read opens the next one
		}
	}
	return n, err
}

func (c *chunkReader) Close() {
	if c.cur != nil {
		_ = c.cur.Close()
		c.cur = nil
	}
}

// cacheHousekeep is the cache's share of a housekeeping round.
func (s *Service) cacheHousekeep(ctx context.Context) (db.ActionsCacheHousekeepRow, error) {
	rows, err := s.q().ActionsCacheHousekeep(ctx, db.ActionsCacheHousekeepParams{Quota: s.cacheQuota,
		UnusedBefore: s.now().Add(-CacheUnused), Lim: HousekeepLimit})
	if err != nil || len(rows) == 0 {
		return db.ActionsCacheHousekeepRow{}, err
	}
	return rows[0], nil
}
