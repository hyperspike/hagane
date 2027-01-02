package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/blobstore"
	orgexport "github.com/hyperspike/hagane/internal/export"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Imports of org exports (E3, docs/design/org-export.md): an export
// brought into an empty org.

// orgImportPartMax is the most a part may be: an export's parts end after
// the unit that passes 4 GiB, so one big repo makes a big part.
const orgImportPartMax = 64 << 30

func (s *Server) orgImportOf(ctx context.Context, oid, id uuid.UUID) (api.OrgExportImport, error) {
	rows, err := q(ctx).OrgImports(ctx, db.OrgImportsParams{OrgID: oid, ID: &id, Lim: 1})
	if err != nil {
		return api.OrgExportImport{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.OrgExportImport{}, problem(http.StatusNotFound, "not_found", "The org has no such import.")
	}
	by, err := refs(ctx, []uuid.UUID{rows[0].RequestedBy})
	if err != nil {
		return api.OrgExportImport{}, internalError(err)
	}
	x := orgImportAPI(rows[0], by)
	if err := s.orgImportOrigins(ctx, oid, []*api.OrgExportImport{&x}); err != nil {
		return api.OrgExportImport{}, err
	}
	return x, nil
}

// orgImportOrigins says where imports fetched from elsewhere came from.
func (s *Server) orgImportOrigins(ctx context.Context, oid uuid.UUID, xs []*api.OrgExportImport) error {
	rows, err := q(ctx).OrgImportOrigins(ctx, oid)
	if err != nil {
		return internalError(err)
	}
	for _, r := range rows {
		for _, x := range xs {
			if x.Id == r.ImportID {
				x.Source = api.ExportImportSource{Kind: api.ExportImportSourceKind(r.Kind), Url: r.Url, Org: r.Org, ExportId: r.ExportID}
			}
		}
	}
	return nil
}

func orgImportAPI(r db.OrgImportsRow, by map[uuid.UUID]api.PrincipalRef) api.OrgExportImport {
	x := api.OrgExportImport{Id: r.ID, State: api.ExportImportState(r.State), Parts: int(r.Parts), PartsHere: int(r.PartsHere),
		RequestedBy: personOf(by, r.RequestedBy), Units: int(r.Units), UnitsDone: int(r.UnitsDone), Error: r.Error, CreatedAt: r.CreatedAt,
		StartedAt: timeOrNil(r.StartedAt), FinishedAt: timeOrNil(r.FinishedAt), Counts: map[string]int64{}, People: map[string]int64{},
		LeftOut: []api.ExportImportLeftOut{}}
	// The last step, the end, isn't counted as the others are: a finished
	// import has done them all.
	if x.State == api.ExportImportFinished {
		x.UnitsDone = x.Units
	}
	if r.FromExport != uuid.Nil {
		x.FromExport = &r.FromExport
	}
	_ = json.Unmarshal(r.Counts, &x.Counts)
	_ = json.Unmarshal(r.People, &x.People)
	var left map[string]struct {
		Count int64  `json:"count"`
		Why   string `json:"why"`
	}
	_ = json.Unmarshal(r.LeftOut, &left)
	for k, v := range left {
		x.LeftOut = append(x.LeftOut, api.ExportImportLeftOut{Kind: k, Count: v.Count, Why: v.Why})
	}
	slices.SortFunc(x.LeftOut, func(a, b api.ExportImportLeftOut) int { return cmpString(a.Kind, b.Kind) })
	return x
}

func cmpString(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func (s *Server) ListOrgExportImports(ctx context.Context, req api.ListOrgExportImportsRequestObject) (api.ListOrgExportImportsResponseObject, error) {
	oid, err := s.exportOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).OrgImports(ctx, db.OrgImportsParams{OrgID: oid, Lim: int32(limitOr(req.Params.Limit))}) // #nosec G115 -- the limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.RequestedBy)
	}
	by, err := refs(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.ListOrgExportImports200JSONResponse{Items: []api.OrgExportImport{}}
	for _, r := range rows {
		page.Items = append(page.Items, orgImportAPI(r, by))
	}
	xs := make([]*api.OrgExportImport, len(page.Items))
	for i := range page.Items {
		xs[i] = &page.Items[i]
	}
	if err := s.orgImportOrigins(ctx, oid, xs); err != nil {
		return nil, err
	}
	return page, nil
}

func (s *Server) CreateOrgExportImport(ctx context.Context, req api.CreateOrgExportImportRequestObject) (api.CreateOrgExportImportResponseObject, error) {
	if s.blobs == nil {
		return nil, noExports()
	}
	if s.ExportRepos() == nil {
		return nil, problem(http.StatusServiceUnavailable, "not_configured", "This forge's gitdb can't import a git bundle.")
	}
	oid, err := s.exportOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	arg := db.CreateOrgImportParams{OrgID: oid, Now: s.now()}
	given := 0
	for _, b := range []bool{req.Body.FromExport != uuid.Nil, req.Body.Parts != 0, req.Body.FromHagane.Url != "", req.Body.FromBucket.Url != ""} {
		if b {
			given++
		}
	}
	switch {
	case given > 1:
		return nil, problem(http.StatusBadRequest, "invalid_request", "Give one of from_export, from_hagane, from_bucket or parts.")
	case req.Body.FromHagane.Url != "" || req.Body.FromBucket.Url != "":
		return s.createOrgImportFrom(ctx, oid, req.Body)
	case req.Body.FromExport != uuid.Nil:
		arg.FromExport = &req.Body.FromExport
	case req.Body.Parts != 0:
		arg.Parts = int32(req.Body.Parts) // #nosec G115 -- the spec bounds parts to 1-100000
	default:
		return nil, problem(http.StatusBadRequest, "invalid_request", "Give from_export, from_hagane or from_bucket, or how many parts you'll upload.")
	}
	id, err := q(ctx).CreateOrgImport(ctx, arg)
	switch {
	case store.IsCode(err, "55000"):
		return nil, problem(http.StatusConflict, "not_empty", "An export is brought only into an org with no repositories.")
	case store.IsCode(err, "P0002"):
		return nil, problem(http.StatusNotFound, "not_found", "No finished export of this enterprise's has that id.")
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusNotFound, "not_found", "No finished export of this enterprise's has that id.")
	case err != nil:
		return nil, internalError(err)
	case id == uuid.Nil:
		return nil, problem(http.StatusConflict, "busy", "An import into the org is already going.")
	}
	x, err := s.orgImportOf(ctx, oid, id)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "export-import:"+id.String(), map[string]any{"from_export": arg.FromExport, "parts": x.Parts}
	return api.CreateOrgExportImport202JSONResponse(x), nil
}

func (s *Server) GetOrgExportImport(ctx context.Context, req api.GetOrgExportImportRequestObject) (api.GetOrgExportImportResponseObject, error) {
	oid, err := s.exportOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	x, err := s.orgImportOf(ctx, oid, req.ImportId)
	if err != nil {
		return nil, err
	}
	return api.GetOrgExportImport200JSONResponse(x), nil
}

func (s *Server) UploadOrgExportImportPart(ctx context.Context, req api.UploadOrgExportImportPartRequestObject) (api.UploadOrgExportImportPartResponseObject, error) {
	if s.blobs == nil {
		return nil, noExports()
	}
	oid, err := s.exportOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if _, err := s.orgImportOf(ctx, oid, req.ImportId); err != nil {
		return nil, err
	}
	// An import has at most 100000 parts, so a number past int32 is none
	// of them; it's refused before the upload is read.
	if req.N > math.MaxInt32 {
		return nil, problem(http.StatusBadRequest, "no_such_part", "The import has no part with that number.")
	}
	// Spooled, for its size and hash, then stored.
	f, err := os.CreateTemp(os.Getenv("HAGANE_EXPORT_DIR"), "import-part-")
	if err != nil {
		return nil, internalError(err)
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }() // #nosec G703 -- f.Name() is the name os.CreateTemp just gave f
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(req.Body, orgImportPartMax+1))
	if err != nil {
		return nil, problem(http.StatusBadRequest, "invalid_request", "The part didn't arrive whole.")
	}
	if n > orgImportPartMax {
		return nil, problem(http.StatusRequestEntityTooLarge, "too_large", "A part is at most 64 GiB.")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, internalError(err)
	}
	key := "imports/" + oid.String() + "/" + req.ImportId.String() + "/" + uuid.NewString() + ".tar"
	if err := s.blobs.Put(ctx, key, f, n); err != nil {
		return nil, internalError(err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	old, err := q(ctx).OrgImportPart(ctx, db.OrgImportPartParams{OrgID: oid, ID: req.ImportId, N: int32(req.N), Key: key, Size: n, Sha256: sum, Now: s.now()}) // #nosec G115 -- req.N past MaxInt32 is refused above
	if err == nil {
		switch old {
		case "missing":
			err = problem(http.StatusNotFound, "not_found", "The org has no such import.")
		case "not_uploading":
			err = problem(http.StatusConflict, "not_uploading", "Every part of this import is here already, or it was made from an export.")
		case "no_such_part":
			err = problem(http.StatusBadRequest, "no_such_part", "The import has no part with that number.")
		}
	} else {
		err = internalError(err)
	}
	if err != nil {
		_ = s.blobs.Delete(context.WithoutCancel(ctx), key)
		return nil, err
	}
	if old != "" {
		_ = s.blobs.Delete(context.WithoutCancel(ctx), old)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "export-import:"+req.ImportId.String(), map[string]any{"part": req.N, "size": n, "sha256": sum}
	return api.UploadOrgExportImportPart204Response{}, nil
}

// createOrgImportFrom asks for an import of an export where it is: another
// Hagane's, through its API, or a bucket's. The parts are listed now, so a
// wrong address or refused credentials are said now; the worker fetches
// them. The credential is sealed, and forgotten when the import ends.
func (s *Server) createOrgImportFrom(ctx context.Context, oid uuid.UUID, b *api.CreateOrgExportImport) (api.CreateOrgExportImportResponseObject, error) {
	if s.imports.HTTP == nil {
		return nil, problem(http.StatusServiceUnavailable, "not_configured", "This forge can't reach other addresses.")
	}
	if _, ok := s.seal.(secrets.None); ok {
		return nil, problem(http.StatusServiceUnavailable, "not_configured", "This forge has no secret store, so it can't hold the credentials.")
	}
	var src orgexport.Source
	var parts []orgexport.SourcePart
	var err error
	if h := b.FromHagane; h.Url != "" {
		if h.Token == "" || h.Org == "" || h.ExportId == uuid.Nil {
			return nil, problem(http.StatusBadRequest, "invalid_request", "Give the other Hagane's address, the org there, its export's id and a token.")
		}
		src = orgexport.Source{Kind: "hagane", Org: h.Org, ExportID: h.ExportId.String(), Secret: h.Token}
		if src.URL, err = orgexport.CheckHaganeURL(h.Url, s.imports.Insecure); err == nil {
			parts, err = orgexport.ListHagane(ctx, s.imports.HTTP, src)
		}
	} else {
		k := b.FromBucket
		if k.AccessKeyId == "" || k.SecretAccessKey == "" {
			return nil, problem(http.StatusBadRequest, "invalid_request", "Give the bucket's credentials: this Hagane's own are never used for a bucket someone names.")
		}
		src = orgexport.Source{Kind: "bucket", URL: strings.TrimSuffix(strings.TrimSpace(k.Url), "/"), Endpoint: k.Endpoint, Region: k.Region,
			PathStyle: k.PathStyle, AccessKey: k.AccessKeyId, Secret: k.SecretAccessKey}
		var bucket *blobstore.S3
		if bucket, err = orgexport.OpenBucket(ctx, s.imports.HTTP, src, s.imports.Insecure); err == nil {
			parts, err = orgexport.ListBucket(ctx, bucket)
		}
	}
	if se := (orgexport.SourceError{}); errors.As(err, &se) {
		return nil, problem(http.StatusUnprocessableEntity, "source", se.Msg)
	}
	if err != nil {
		return nil, problem(http.StatusBadGateway, "source", err.Error())
	}
	if len(parts) > 100000 {
		return nil, problem(http.StatusUnprocessableEntity, "source", "The export has more parts than an import takes.")
	}
	id := uuid.New()
	sealed, err := s.seal.Seal(ctx, src.Secret, secrets.AAD("org_import_sources", "secret", id.String()))
	if err != nil {
		return nil, internalError(err)
	}
	listed, _ := json.Marshal(parts)
	got, err := q(ctx).CreateOrgImportFrom(ctx, db.CreateOrgImportFromParams{ID: id, OrgID: oid, Kind: src.Kind, Url: src.URL, Org: src.Org,
		ExportID: src.ExportID, Endpoint: src.Endpoint, Region: src.Region, PathStyle: src.PathStyle, AccessKey: src.AccessKey,
		Secret: sealed, Parts: listed, Now: s.now()})
	switch {
	case store.IsCode(err, "55000"):
		return nil, problem(http.StatusConflict, "not_empty", "An export is brought only into an org with no repositories.")
	case store.IsCode(err, "42501"), store.IsCode(err, "P0002"):
		return nil, problem(http.StatusNotFound, "not_found", "No such org.")
	case err != nil:
		return nil, internalError(err)
	case got == uuid.Nil:
		return nil, problem(http.StatusConflict, "busy", "An import into the org is already going.")
	}
	x, err := s.orgImportOf(ctx, oid, id)
	if err != nil {
		return nil, err
	}
	// Where from, never the credential.
	st := stateFrom(ctx)
	st.resource, st.detail = "export-import:"+id.String(), map[string]any{"from": src.Kind, "url": src.URL, "org": src.Org,
		"export_id": src.ExportID, "parts": len(parts)}
	return api.CreateOrgExportImport202JSONResponse(x), nil
}
