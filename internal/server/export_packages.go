package server

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"

	"github.com/hyperspike/hagane/internal/blobstore"
)

// PackageContent is a package's manifest or blob from the storage
// registry, by digest, for an org export's packages (internal/export).
// One the registry doesn't have is blobstore.ErrNotFound.
func (s *Server) PackageContent(ctx context.Context, repo, image, digest string, manifest bool) (io.ReadCloser, error) {
	g := s.registry
	if g == nil {
		return nil, blobstore.ErrNotFound
	}
	name := packageName{image: image}.storage(repo)
	tok, err := g.token(ctx, storageAccess(name, actPull))
	if err != nil {
		return nil, err
	}
	kind := "blobs"
	if manifest {
		kind = "manifests"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.url("/v2/"+name+"/"+kind+"/"+digest, nil).String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if manifest {
		req.Header["Accept"] = slices.Sorted(maps.Keys(manifestTypes))
	}
	// A blob may be a redirect to its presigned URL, which the client
	// follows without the token.
	res, err := (&http.Client{Transport: g.Transport}).Do(req)
	if err != nil {
		return nil, err
	}
	switch res.StatusCode {
	case http.StatusOK:
		return res.Body, nil
	case http.StatusNotFound:
		_ = res.Body.Close()
		return nil, blobstore.ErrNotFound
	}
	_ = res.Body.Close()
	return nil, fmt.Errorf("registry: %s %s: %s", kind, digest, res.Status)
}
