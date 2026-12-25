package server

import (
	"context"
	"mime"
	"net/http"
	"runtime/debug"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/sbom"
)

// GetGraphSBOM is the getGraphSBOM operation: the branch's dependencies,
// as its graph found them, as CycloneDX or SPDX (docs/design/sbom.md).
func (s *Server) GetGraphSBOM(ctx context.Context, req api.GetGraphSBOMRequestObject) (api.GetGraphSBOMResponseObject, error) {
	p, r := req.Params, s.repoFrom(ctx)
	format := p.Format
	if format == "" {
		format = api.Cyclonedx
	}
	if !format.Valid() {
		return nil, invalid("format", "cyclonedx or spdx")
	}
	full := r.Owner + "/" + r.Name
	var commit string
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-sbom-"+string(format), p.IfNoneMatch, func(repo GraphRepo) ([]byte, error) {
		d, err := s.graph.SBOM(ctx, repo, p.Ref)
		if err != nil {
			return nil, err
		}
		d.Repo, d.URL, d.Tool, commit = full, s.baseURL+"/"+full, toolVersion(), d.Commit
		if format == api.Spdx {
			return sbom.SPDX(d)
		}
		return sbom.CycloneDX(d)
	})
	if err != nil {
		return nil, err
	}
	if same {
		return api.GetGraphSBOM304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, nil
	}
	ctype, ext := "application/vnd.cyclonedx+json", ".cdx.json"
	if format == api.Spdx {
		ctype, ext = "application/spdx+json", ".spdx.json"
	}
	short := commit
	if len(short) > 12 {
		short = short[:12]
	}
	return sbomFile{body: body, etag: etag, ctype: ctype, name: r.Name + "-" + short + ext}, nil
}

// sbomFile is the document, as an attachment of its own type.
type sbomFile struct {
	body              []byte
	etag, ctype, name string
}

func (f sbomFile) VisitGetGraphSBOMResponse(w http.ResponseWriter) error {
	h := w.Header()
	h.Set("Content-Type", f.ctype)
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.name}))
	h.Set("ETag", f.etag)
	h.Set("Cache-Control", cacheRevalidate)
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(f.body)
	return err
}

// toolVersion is Hagane's, as the build recorded it.
func toolVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}
