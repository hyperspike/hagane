package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/signals"
)

// ArchiveFormat is a kind of source archive.
type ArchiveFormat string

// The archives people download.
const (
	ArchiveTarGz ArchiveFormat = "tar.gz"
	ArchiveZip   ArchiveFormat = "zip"
)

var (
	versionTag  = regexp.MustCompile(`^v[0-9]`)
	unsafeInDir = regexp.MustCompile(`[^A-Za-z0-9._+-]+`)
)

// archiveName is an archive's name, and its one directory's: the repo and
// the ref, without a version's v, as GitHub names them.
func archiveName(repo, ref string) string {
	for _, p := range []string{"refs/heads/", "refs/tags/", "refs/"} {
		if n, ok := strings.CutPrefix(ref, p); ok {
			ref = n
			break
		}
	}
	if versionTag.MatchString(ref) {
		ref = ref[1:]
	}
	return repo + "-" + unsafeInDir.ReplaceAllString(ref, "-")
}

func (s *Server) GetArchive(ctx context.Context, req api.GetArchiveRequestObject) (api.GetArchiveResponseObject, error) {
	r, p := s.repoFrom(ctx), req.Params
	if hid, err := s.hidden(ctx); err != nil {
		return nil, err
	} else if hid != nil {
		return nil, hiddenArchive()
	}
	ref, format := p.Ref, ArchiveFormat(p.Format)
	if ref == "" {
		ref = "refs/heads/" + r.DefaultBranch
	}
	if format == "" {
		format = ArchiveTarGz
	}
	commit, ok, err := s.git.ResolveCommit(ctx, r.key(), ref)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return nil, notFound()
	}
	name := archiveName(r.Name, ref)
	// The same commit under the same name is the same files.
	etag := fmt.Sprintf(`W/"%s-%s.%s"`, commit, name, format)
	if p.IfNoneMatch == etag {
		return api.GetArchive304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, nil
	}
	body, err := s.git.SourceArchive(ctx, r.key(), commit, format, name+"/")
	if err != nil {
		return nil, gitError(err)
	}
	if err := s.checkedSignal(ctx, nil, signals.ArchiveDownload, r, map[string]any{"kind": "source", "ref": ref, "commit": commit,
		"format": string(format)}); err != nil {
		_ = body.Close()
		return nil, err
	}
	s.countDownload(ctx, true, strings.TrimPrefix(ref, "refs/tags/"), string(format))
	return archiveBody{ctx: ctx, body: body, etag: etag, name: name + "." + string(format)}, nil
}

// archiveBody streams an archive, as inert as getRawBlob's files. Its
// length isn't known, so a stream that breaks is cut off: ended normally,
// half an archive would look whole.
type archiveBody struct {
	ctx        context.Context
	body       io.ReadCloser
	etag, name string
}

func (b archiveBody) VisitGetArchiveResponse(w http.ResponseWriter) error {
	defer b.body.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(b.name))
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", b.etag)
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, b.body); err != nil {
		slog.WarnContext(b.ctx, "an archive broke off", "archive", b.name, "err", err)
		panic(http.ErrAbortHandler)
	}
	return nil
}
