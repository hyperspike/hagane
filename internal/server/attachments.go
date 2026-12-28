package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Attachments (00106, docs/design/collaboration.md §5). Who reads one is
// the row-security policy's to say.

const (
	maxAttachment         = 25 << 20
	maxAttachmentsPerPost = 10
	// DefaultAttachmentQuota is what a repo's attachments may take.
	DefaultAttachmentQuota = 1 << 30
	// attachmentGrace is how long one that nothing links to is kept.
	attachmentGrace = 24 * time.Hour
	// maxRequest bounds any API request's body: the validator reads it
	// into memory, before anyone is refused.
	maxRequest = 64 << 20
)

func (s *Server) GetAttachmentLimits(context.Context, api.GetAttachmentLimitsRequestObject) (api.GetAttachmentLimitsResponseObject, error) {
	return api.GetAttachmentLimits200JSONResponse{Enabled: s.blobs != nil, MaxBytes: maxAttachment, MaxPerPost: maxAttachmentsPerPost}, nil
}

func noAttachments() error {
	return problem(http.StatusServiceUnavailable, "not_configured", "Attachments aren't kept on this forge.")
}

// inlineType is b's type when it is an image a browser may show, by its
// bytes; not SVG, which can hold scripts.
func inlineType(b []byte) string {
	switch t := http.DetectContentType(b); t {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return t
	}
	return "application/octet-stream"
}

// fileName is a name to keep: its last element, without control or
// direction-changing characters.
func fileName(s string) string {
	s = s[strings.LastIndexAny(s, `/\`)+1:]
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, s))
}

var markdownEscaper = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, "`", "\\`", `*`, `\*`, `_`, `\_`, `<`, `\<`, `!`, `\!`, `&`, `\&`, `~`, `\~`)

func (s *Server) CreateAttachment(ctx context.Context, req api.CreateAttachmentRequestObject) (api.CreateAttachmentResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	if s.blobs == nil {
		return nil, noAttachments()
	}
	name, b, err := readUpload(req.Params.Name, req.Body)
	if err != nil {
		return nil, err
	}
	used, err := q(ctx).AttachmentBytes(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	// Uploads at once may each see room for themselves: the quota is there
	// to stop a store from filling, not to be exact.
	if used+int64(len(b)) > s.attachmentQuota {
		return nil, problem(http.StatusConflict, "quota", "The repository's attachments are full.")
	}
	if err := s.repoStorageFull(ctx, sc.rid, int64(len(b))); err != nil {
		return nil, err
	}
	id := uuid.New()
	key := "attachments/" + sc.rid.String() + "/" + id.String()
	out := attachmentOut(id, name, b)
	actor, _ := sc.actor()
	if err := q(ctx).CreateAttachment(ctx, db.CreateAttachmentParams{ID: id, RepoID: sc.rid, UploaderID: *actor, Name: name,
		ContentType: out.ContentType, Size: out.Size, BlobKey: key, At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	if err := s.putAttachment(ctx, key, b); err != nil {
		return nil, err
	}
	stateFrom(ctx).detail = map[string]any{"attachment": id, "name": name, "size": out.Size}
	return api.CreateAttachment201JSONResponse(out), nil
}

// readUpload is an upload's cleaned name and bytes, or why it is refused.
func readUpload(name string, body io.Reader) (string, []byte, error) {
	name = fileName(name)
	if name == "" {
		return "", nil, problem(http.StatusBadRequest, "invalid_request", "The file has no name.")
	}
	b, err := io.ReadAll(io.LimitReader(body, maxAttachment+1))
	switch {
	case err != nil:
		return "", nil, problem(http.StatusBadRequest, "invalid_request", "The file didn't arrive whole.")
	case len(b) == 0:
		return "", nil, problem(http.StatusBadRequest, "empty_file", "The file is empty.")
	case len(b) > maxAttachment:
		return "", nil, problem(http.StatusBadRequest, "file_too_large", "The file is over "+strconv.Itoa(maxAttachment>>20)+" MiB.")
	}
	return name, b, nil
}

// attachmentOut is a new attachment as the API shows it, with the
// Markdown that links to it.
func attachmentOut(id uuid.UUID, name string, b []byte) api.Attachment {
	out := api.Attachment{Id: id, Name: name, Size: int64(len(b)), ContentType: inlineType(b),
		Markdown: "[" + markdownEscaper.Replace(name) + "](/attachments/" + id.String() + ")"}
	if out.ContentType != "application/octet-stream" {
		out.Markdown = "!" + out.Markdown
	}
	return out
}

// putAttachment stores an attachment's bytes; the row is in the request's
// transaction, which a failure rolls back.
func (s *Server) putAttachment(ctx context.Context, key string, b []byte) error {
	if err := s.blobs.Put(ctx, key, strings.NewReader(string(b)), int64(len(b))); err != nil {
		if derr := s.blobs.Delete(context.WithoutCancel(ctx), key); derr != nil {
			slog.WarnContext(ctx, "server: a failed attachment's blob", "key", key, "err", derr)
		}
		return internalError(err)
	}
	return nil
}

// serveAttachment answers a download of a, as getAttachment does.
func (s *Server) serveAttachment(ctx context.Context, a db.Attachment, ifNoneMatch api.IfNoneMatchParam) (attachmentBody, bool, error) {
	etag := `"` + a.ID.String() + `"` // its bytes never change
	if etagMatches(ifNoneMatch, etag) {
		return attachmentBody{etag: etag}, false, nil
	}
	body, err := s.blobs.Get(context.WithoutCancel(ctx), a.BlobKey)
	if errors.Is(err, blobstore.ErrNotFound) {
		slog.ErrorContext(ctx, "server: an attachment's blob is gone", "key", a.BlobKey)
		return attachmentBody{}, false, notFound()
	}
	if err != nil {
		return attachmentBody{}, false, internalError(err)
	}
	return attachmentBody{api.GetAttachment200ApplicationoctetStreamResponse{Body: body, ContentLength: a.Size}, a.ContentType, a.Name, etag}, true, nil
}

func (s *Server) GetAttachment(ctx context.Context, req api.GetAttachmentRequestObject) (api.GetAttachmentResponseObject, error) {
	if s.blobs == nil {
		return nil, noAttachments()
	}
	a, err := q(ctx).GetAttachment(ctx, db.GetAttachmentParams{RepoID: uuid.MustParse(s.repoFrom(ctx).ID), ID: req.AttachmentId})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	out, ok, err := s.serveAttachment(ctx, a, req.Params.IfNoneMatch)
	if err != nil {
		return nil, err
	}
	if !ok {
		return api.GetAttachment304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: out.etag}}, nil
	}
	return out, nil
}

// attachmentBody serves an attachment, inert on the forge's own origin.
type attachmentBody struct {
	api.GetAttachment200ApplicationoctetStreamResponse
	contentType, name, etag string
}

func (b attachmentBody) VisitGetAttachmentResponse(w http.ResponseWriter) error {
	if c, ok := b.Body.(io.Closer); ok {
		defer c.Close()
	}
	how := "attachment"
	if b.contentType != "application/octet-stream" {
		how = "inline"
	}
	h := w.Header()
	h.Set("Content-Type", b.contentType)
	h.Set("Content-Length", strconv.FormatInt(b.ContentLength, 10))
	h.Set("Content-Disposition", how+"; filename*=UTF-8''"+url.PathEscape(b.name))
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "private, no-cache") // asked again each time: access can end
	h.Set("ETag", b.etag)
	w.WriteHeader(http.StatusOK)
	_, err := io.Copy(w, b.Body)
	return err
}

var attachmentLink = regexp.MustCompile(`/attachments/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b`)

// attachmentsNamed are the attachments body links to, each once.
func attachmentsNamed(body string) []uuid.UUID {
	named := []uuid.UUID{}
	for _, m := range attachmentLink.FindAllStringSubmatch(body, -1) {
		if id, err := uuid.Parse(m[1]); err == nil && !slices.Contains(named, id) {
			named = append(named, id)
		}
	}
	return named
}

// setAttachments records what a text of an issue's links to, as it is
// written, edited or, with no body, deleted; a pending review's too.
func (s *Server) setAttachments(ctx context.Context, issue uuid.UUID, part refPart, body string) error {
	named := attachmentsNamed(body)
	if len(named) > maxAttachmentsPerPost {
		return problem(http.StatusBadRequest, "too_many_attachments", "A text links to at most "+strconv.Itoa(maxAttachmentsPerPost)+" attachments.")
	}
	seen := []uuid.UUID{}
	if len(named) > 0 {
		var err error
		if seen, err = q(ctx).SeenAttachments(ctx, db.SeenAttachmentsParams{RepoID: uuid.MustParse(s.repoFrom(ctx).ID), Ids: named}); err != nil {
			return internalError(err)
		}
	}
	if err := q(ctx).SetAttachments(ctx, db.SetAttachmentsParams{Issue: issue, Comment: part.comment, Review: part.review, Line: part.line,
		Named: named, Seen: seen}); err != nil {
		return internalError(err)
	}
	return nil
}

// ExpireAttachments deletes those nothing has linked to for a day. Their
// blobs go through blob_garbage, which Actions' housekeeping empties.
func (s *Server) ExpireAttachments(ctx context.Context) (int64, error) {
	var total int64
	for {
		n, err := s.store.Queries().ExpireAttachments(ctx, db.ExpireAttachmentsParams{Before: s.now().Add(-attachmentGrace), Lim: 500})
		total += n
		if err != nil || n < 500 {
			return total, err
		}
	}
}

// RunAttachments expires them every interval until ctx ends.
func (s *Server) RunAttachments(ctx context.Context, every time.Duration) {
	for {
		var n int64
		if err := metrics.Run(ctx, "attachments", func(ctx context.Context) (err error) { n, err = s.ExpireAttachments(ctx); return err }); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("attachments: expiry", "err", err)
		} else if n > 0 {
			slog.Info("attachments: expired", "n", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
