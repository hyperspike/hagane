package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Artifacts (S4 A6): jobs upload them through the ArtifactService
// (internal/actions/artifacts.go); people list, download and delete them
// here.

func (s *Server) ListRunArtifacts(ctx context.Context, req api.ListRunArtifactsRequestObject) (api.ListRunArtifactsResponseObject, error) {
	r, _, err := s.run(ctx, req.RunNumber)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).RunArtifacts(ctx, db.RunArtifactsParams{Run: r.ID, Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	page := api.WorkflowArtifactPage{Items: []api.WorkflowArtifact{}}
	for _, a := range rows {
		page.Items = append(page.Items, api.WorkflowArtifact{Id: a.ID, Name: a.Name, Size: a.Size, ContentType: a.ContentType,
			Attempt: int(a.Attempt), JobId: a.JobID, Digest: a.Hash, CreatedAt: a.CreatedAt, ExpiresAt: a.ExpiresAt})
	}
	return api.ListRunArtifacts200JSONResponse(page), nil
}

func (s *Server) DownloadArtifact(ctx context.Context, req api.DownloadArtifactRequestObject) (api.DownloadArtifactResponseObject, error) {
	if s.blobs == nil {
		return nil, problem(http.StatusServiceUnavailable, "not_configured", "Artifacts aren't kept on this forge.")
	}
	a, err := q(ctx).RepoArtifact(ctx, db.RepoArtifactParams{ID: req.ArtifactId, Repo: uuid.MustParse(s.repoFrom(ctx).ID), Now: s.now()})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	// The blobs are read after the transaction, as getRawBlob's are.
	return artifactBody{DownloadArtifact200ApplicationoctetStreamResponse: api.DownloadArtifact200ApplicationoctetStreamResponse{
		Body: &blobReader{ctx: context.WithoutCancel(ctx), store: s.blobs, keys: a.Keys}, ContentLength: a.Size},
		contentType: a.ContentType, name: a.Name}, nil
}

// artifactBody serves an artifact's bytes, inert as getRawBlob's are: a
// job made them.
type artifactBody struct {
	api.DownloadArtifact200ApplicationoctetStreamResponse
	contentType, name string
}

func (b artifactBody) VisitDownloadArtifactResponse(w http.ResponseWriter) error {
	// Always octet-stream: what a job made is opaque here (content_type
	// in the list says what the job called it).
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(b.ContentLength, 10))
	name := b.name
	if b.contentType == "application/zip" {
		name += ".zip"
	}
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if c, ok := b.Body.(io.Closer); ok {
		defer c.Close()
	}
	_, err := io.Copy(w, b.Body)
	return err
}

// blobReader reads keys' blobs in turn.
type blobReader struct {
	ctx   context.Context
	store blobstore.Store
	keys  []string
	cur   io.ReadCloser
}

func (r *blobReader) Read(p []byte) (int, error) {
	for {
		if r.cur == nil {
			if len(r.keys) == 0 {
				return 0, io.EOF
			}
			rc, err := r.store.Get(r.ctx, r.keys[0])
			if err != nil {
				slog.ErrorContext(r.ctx, "server: an artifact's blob", "key", r.keys[0], "err", err)
				return 0, err
			}
			r.cur, r.keys = rc, r.keys[1:]
		}
		n, err := r.cur.Read(p)
		if err == io.EOF {
			_ = r.cur.Close()
			r.cur = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

func (r *blobReader) Close() error {
	if r.cur != nil {
		return r.cur.Close()
	}
	return nil
}

func (s *Server) DeleteArtifact(ctx context.Context, req api.DeleteArtifactRequestObject) (api.DeleteArtifactResponseObject, error) {
	keys, err := q(ctx).ArtifactRemove(ctx, db.ArtifactRemoveParams{Repo: uuid.MustParse(s.repoFrom(ctx).ID), ID: req.ArtifactId})
	if err != nil {
		return nil, internalError(err)
	}
	if keys == nil {
		return nil, notFound()
	}
	st := stateFrom(ctx)
	st.resource = "workflow_artifact:" + strconv.FormatInt(req.ArtifactId, 10)
	if s.blobs != nil {
		afterCommit(ctx, func(ctx context.Context) {
			for _, k := range keys {
				if err := s.blobs.Delete(ctx, k); err != nil {
					slog.WarnContext(ctx, "server: an artifact's blob", "key", k, "err", err)
				}
			}
		})
	}
	return api.DeleteArtifact204Response{}, nil
}
