package server

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Org export (docs/design/org-export.md). The work is internal/export's
// worker; these are the job and its parts.

func noExports() error {
	return problem(http.StatusServiceUnavailable, "not_configured", "Exports are written to the blob store, and this forge has none.")
}

func (s *Server) exportOrg(ctx context.Context, org string) (uuid.UUID, error) {
	o, err := q(ctx).AuthorizeOrg(ctx, org)
	if err != nil {
		return uuid.Nil, internalError(err)
	}
	return o.OrgID, nil
}

// exportOf reads an export, with its parts once it's finished.
func (s *Server) exportOf(ctx context.Context, oid, id uuid.UUID) (api.OrgExport, error) {
	rows, err := q(ctx).Exports(ctx, db.ExportsParams{OrgID: oid, ID: &id, Lim: 1})
	if err != nil {
		return api.OrgExport{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.OrgExport{}, problem(http.StatusNotFound, "not_found", "The org has no such export.")
	}
	by, err := refs(ctx, []uuid.UUID{rows[0].RequestedBy})
	if err != nil {
		return api.OrgExport{}, internalError(err)
	}
	x := exportAPI(rows[0], by)
	if x.State == api.ExportFinished {
		parts, err := q(ctx).ExportParts(ctx, db.ExportPartsParams{OrgID: oid, ID: id})
		if err != nil {
			return api.OrgExport{}, internalError(err)
		}
		for _, p := range parts {
			x.Parts = append(x.Parts, api.ExportPart{N: int(p.N), Size: p.Size, Sha256: p.Sha256})
		}
	}
	return x, nil
}

func exportAPI(r db.ExportsRow, by map[uuid.UUID]api.PrincipalRef) api.OrgExport {
	x := api.OrgExport{Id: r.ID, State: api.ExportState(r.State), Include: []api.ExportInclude{}, RequestedBy: refOf(by, &r.RequestedBy),
		CreatedAt: r.CreatedAt, StartedAt: timeOrNil(r.StartedAt), FinishedAt: timeOrNil(r.FinishedAt), ExpiresAt: timeOrNil(r.ExpiresAt),
		DeletedAt: timeOrNil(r.DeletedAt), Error: r.Error, Units: int(r.Units), UnitsDone: int(r.UnitsDone), Bytes: r.Bytes,
		Counts: map[string]int64{}, Parts: []api.ExportPart{}}
	for _, i := range r.Include {
		x.Include = append(x.Include, api.ExportInclude(i))
	}
	_ = json.Unmarshal(r.Counts, &x.Counts)
	return x
}

func (s *Server) ListOrgExports(ctx context.Context, req api.ListOrgExportsRequestObject) (api.ListOrgExportsResponseObject, error) {
	oid, err := s.exportOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	arg := db.ExportsParams{OrgID: oid, Lim: int32(lim) + 1} // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if c := string(req.Params.Cursor); c != "" {
		at, id, err := decodeNotificationCursor(c)
		if err != nil {
			return nil, err
		}
		arg.BeforeAt, arg.BeforeID = &at, &id
	}
	rows, err := q(ctx).Exports(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.OrgExportPage{Items: []api.OrgExport{}}
	if len(rows) > lim {
		rows = rows[:lim]
		page.NextCursor = encodeCursor(strconv.FormatInt(rows[lim-1].CreatedAt.UnixMicro(), 10) + "|" + rows[lim-1].ID.String())
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.RequestedBy
	}
	by, err := refs(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range rows {
		x := exportAPI(r, by)
		// A finished one's parts, to download from the list.
		if x.State == api.ExportFinished {
			parts, err := q(ctx).ExportParts(ctx, db.ExportPartsParams{OrgID: oid, ID: r.ID})
			if err != nil {
				return nil, internalError(err)
			}
			for _, p := range parts {
				x.Parts = append(x.Parts, api.ExportPart{N: int(p.N), Size: p.Size, Sha256: p.Sha256})
			}
		}
		page.Items = append(page.Items, x)
	}
	return api.ListOrgExports200JSONResponse(page), nil
}

func (s *Server) CreateOrgExport(ctx context.Context, req api.CreateOrgExportRequestObject) (api.CreateOrgExportResponseObject, error) {
	if s.blobs == nil {
		return nil, noExports()
	}
	oid, err := s.exportOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	include := []string{}
	if req.Body != nil {
		for _, i := range req.Body.Include {
			include = append(include, string(i))
		}
	}
	id, err := q(ctx).CreateExport(ctx, db.CreateExportParams{OrgID: oid, Include: include, Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if id == uuid.Nil {
		return nil, problem(http.StatusConflict, "busy", "An export of the org is already queued or running.")
	}
	x, err := s.exportOf(ctx, oid, id)
	if err != nil {
		return nil, err
	}
	auditExport(ctx, x.Id, map[string]any{"include": include})
	return api.CreateOrgExport202JSONResponse(x), nil
}

func (s *Server) GetOrgExport(ctx context.Context, req api.GetOrgExportRequestObject) (api.GetOrgExportResponseObject, error) {
	oid, err := s.exportOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	x, err := s.exportOf(ctx, oid, req.ExportId)
	if err != nil {
		return nil, err
	}
	return api.GetOrgExport200JSONResponse(x), nil
}

func (s *Server) DeleteOrgExport(ctx context.Context, req api.DeleteOrgExportRequestObject) (api.DeleteOrgExportResponseObject, error) {
	oid, err := s.exportOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	gone, err := q(ctx).DeleteExport(ctx, db.DeleteExportParams{OrgID: oid, ID: req.ExportId, Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if !gone {
		return nil, problem(http.StatusNotFound, "not_found", "The org has no such export, or it's deleted already.")
	}
	auditExport(ctx, req.ExportId, nil)
	return api.DeleteOrgExport204Response{}, nil
}

func (s *Server) DownloadOrgExportPart(ctx context.Context, req api.DownloadOrgExportPartRequestObject) (api.DownloadOrgExportPartResponseObject, error) {
	if s.blobs == nil {
		return nil, noExports()
	}
	oid, err := s.exportOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ExportPart(ctx, db.ExportPartParams{OrgID: oid, ID: req.ExportId, N: int32(min(req.N, 1<<30))}) // #nosec G115 -- n is at least 1 (the spec) and at most 1<<30 here
	if err != nil {
		return nil, internalError(err)
	}
	if len(rows) == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "The org has no such part of a finished export.")
	}
	p := rows[0]
	rc, err := s.blobs.Get(ctx, p.Key)
	if errors.Is(err, blobstore.ErrNotFound) {
		return nil, problem(http.StatusNotFound, "not_found", "The part is gone from storage.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	// Closed at the end, or when the request ends: a download dropped
	// partway leaves nothing open.
	context.AfterFunc(ctx, func() { _ = rc.Close() })
	// The body is read after the transaction commits: the audit record is
	// of the download asked for, as an attachment's would be.
	st := stateFrom(ctx)
	st.wrote = true
	auditExport(ctx, req.ExportId, map[string]any{"part": req.N, "size": p.Size, "sha256": p.Sha256})
	sum, _ := hex.DecodeString(p.Sha256)
	name := fmt.Sprintf("%s-export-%s-%04d.tar", req.Org, req.ExportId.String()[:8], req.N)
	return api.DownloadOrgExportPart200ApplicationxTarResponse{Body: closingReader{rc}, ContentLength: p.Size,
		Headers: api.DownloadOrgExportPart200ResponseHeaders{ContentDisposition: `attachment; filename="` + name + `"`,
			Digest: "sha-256=" + base64.StdEncoding.EncodeToString(sum)}}, nil
}

// auditExport names the export in the request's audit record.
func auditExport(ctx context.Context, id uuid.UUID, detail map[string]any) {
	st := stateFrom(ctx)
	st.resource = "export:" + id.String()
	st.detail = detail
}

// closingReader closes its stream once it's read to the end or fails: a
// strict response copies a body without closing it.
type closingReader struct{ rc io.ReadCloser }

func (c closingReader) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	if err != nil {
		_ = c.rc.Close()
	}
	return n, err
}
