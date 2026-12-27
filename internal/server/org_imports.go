package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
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
	return orgImportAPI(rows[0], by), nil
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
	rows, err := q(ctx).OrgImports(ctx, db.OrgImportsParams{OrgID: oid, Lim: int32(limitOr(req.Params.Limit))})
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
	switch {
	case req.Body.FromExport != uuid.Nil && req.Body.Parts != 0:
		return nil, problem(http.StatusBadRequest, "invalid_request", "Give from_export or parts, not both.")
	case req.Body.FromExport != uuid.Nil:
		arg.FromExport = &req.Body.FromExport
	case req.Body.Parts != 0:
		arg.Parts = int32(req.Body.Parts)
	default:
		return nil, problem(http.StatusBadRequest, "invalid_request", "Give from_export, or how many parts you'll upload.")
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
	// Spooled, for its size and hash, then stored.
	f, err := os.CreateTemp(os.Getenv("HAGANE_EXPORT_DIR"), "import-part-")
	if err != nil {
		return nil, internalError(err)
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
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
	old, err := q(ctx).OrgImportPart(ctx, db.OrgImportPartParams{OrgID: oid, ID: req.ImportId, N: int32(req.N), Key: key, Size: n, Sha256: sum, Now: s.now()})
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
