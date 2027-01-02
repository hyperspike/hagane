package server

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A legal hold's export of direct conversations (E4,
// docs/design/org-export.md): the org export's job and format, for an
// enterprise's holds.

func (s *Server) holdExportOf(ctx context.Context, eid, hid, id uuid.UUID) (api.HoldExport, error) {
	rows, err := q(ctx).HoldExports(ctx, db.HoldExportsParams{EnterpriseID: eid, HoldID: hid, ID: &id, Lim: 1})
	if err != nil {
		return api.HoldExport{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.HoldExport{}, problem(http.StatusNotFound, "not_found", "The hold has no such export.")
	}
	by, err := refs(ctx, []uuid.UUID{rows[0].RequestedBy})
	if err != nil {
		return api.HoldExport{}, internalError(err)
	}
	x := holdExportAPI(rows[0], by)
	if x.State == api.ExportFinished {
		parts, err := q(ctx).HoldExportParts(ctx, db.HoldExportPartsParams{EnterpriseID: eid, HoldID: hid, ID: id})
		if err != nil {
			return api.HoldExport{}, internalError(err)
		}
		for _, p := range parts {
			x.Parts = append(x.Parts, api.ExportPart{N: int(p.N), Size: p.Size, Sha256: p.Sha256})
		}
	}
	return x, nil
}

func holdExportAPI(r db.HoldExportsRow, by map[uuid.UUID]api.PrincipalRef) api.HoldExport {
	x := api.HoldExport{Id: r.ID, State: api.ExportState(r.State), Reason: r.Reason, Custodians: r.Custodians, RequestedBy: refOf(by, &r.RequestedBy),
		CreatedAt: r.CreatedAt, StartedAt: timeOrNil(r.StartedAt), FinishedAt: timeOrNil(r.FinishedAt), ExpiresAt: timeOrNil(r.ExpiresAt),
		DeletedAt: timeOrNil(r.DeletedAt), Error: r.Error, Units: int(r.Units), UnitsDone: int(r.UnitsDone), Bytes: r.Bytes,
		Counts: map[string]int64{}, Parts: []api.ExportPart{}}
	if x.Custodians == nil {
		x.Custodians = []string{}
	}
	_ = json.Unmarshal(r.Counts, &x.Counts)
	return x
}

func auditHoldExport(ctx context.Context, hid, id uuid.UUID, detail map[string]any) {
	st := stateFrom(ctx)
	st.resource = "legal-hold:" + hid.String() + "/export:" + id.String()
	st.detail = detail
}

func (s *Server) ListHoldExports(ctx context.Context, req api.ListHoldExportsRequestObject) (api.ListHoldExportsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).HoldExports(ctx, db.HoldExportsParams{EnterpriseID: eid, HoldID: req.HoldId, Lim: int32(limitOr(req.Params.Limit))}) // #nosec G115 -- the limit is at most 100, the limit parameter's maximum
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
	page := api.ListHoldExports200JSONResponse{Items: []api.HoldExport{}}
	for _, r := range rows {
		x := holdExportAPI(r, by)
		if x.State == api.ExportFinished {
			parts, err := q(ctx).HoldExportParts(ctx, db.HoldExportPartsParams{EnterpriseID: eid, HoldID: req.HoldId, ID: r.ID})
			if err != nil {
				return nil, internalError(err)
			}
			for _, p := range parts {
				x.Parts = append(x.Parts, api.ExportPart{N: int(p.N), Size: p.Size, Sha256: p.Sha256})
			}
		}
		page.Items = append(page.Items, x)
	}
	return page, nil
}

func (s *Server) CreateHoldExport(ctx context.Context, req api.CreateHoldExportRequestObject) (api.CreateHoldExportResponseObject, error) {
	if s.blobs == nil {
		return nil, noExports()
	}
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if strings.TrimSpace(b.Reason) == "" {
		return nil, holdFieldProblem("reason", "Say why: the audit log records it.")
	}
	r, err := q(ctx).CreateHoldExport(ctx, db.CreateHoldExportParams{EnterpriseID: eid, HoldID: req.HoldId, Reason: b.Reason,
		Custodians: append([]string{}, b.Custodians...), Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	switch p := r.Problem; {
	case p == "":
	case p == "forbidden", p == "no_hold":
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise has no such hold.")
	case p == "released":
		return nil, problem(http.StatusConflict, "released", "The hold is released: it keeps nothing to export.")
	case p == "scope":
		return nil, problem(http.StatusConflict, "scope", "An org or repo hold keeps no direct conversation. Place a hold on the user, or on the enterprise.")
	case p == "custodians":
		return nil, holdFieldProblem("custodians", "An enterprise hold's export names whose direct conversations, 1 to 100 logins.")
	case p == "busy":
		return nil, problem(http.StatusConflict, "busy", "An export of direct conversations is already going in this enterprise.")
	case strings.HasPrefix(p, "unknown:"):
		return nil, holdFieldProblem("custodians", fmt.Sprintf("Nobody in the enterprise is %s.", strings.TrimPrefix(p, "unknown:")))
	case strings.HasPrefix(p, "not_held:"):
		return nil, holdFieldProblem("custodians", fmt.Sprintf("The hold isn't on %s.", strings.TrimPrefix(p, "not_held:")))
	default:
		return nil, internalError(errors.New("hold export: " + p))
	}
	x, err := s.holdExportOf(ctx, eid, req.HoldId, r.ID)
	if err != nil {
		return nil, err
	}
	auditHoldExport(ctx, req.HoldId, r.ID, map[string]any{"reason": b.Reason, "custodians": x.Custodians})
	return api.CreateHoldExport202JSONResponse(x), nil
}

func (s *Server) GetHoldExport(ctx context.Context, req api.GetHoldExportRequestObject) (api.GetHoldExportResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	x, err := s.holdExportOf(ctx, eid, req.HoldId, req.ExportId)
	if err != nil {
		return nil, err
	}
	return api.GetHoldExport200JSONResponse(x), nil
}

func (s *Server) DeleteHoldExport(ctx context.Context, req api.DeleteHoldExportRequestObject) (api.DeleteHoldExportResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	gone, err := q(ctx).DeleteHoldExport(ctx, db.DeleteHoldExportParams{EnterpriseID: eid, HoldID: req.HoldId, ID: req.ExportId, Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if !gone {
		return nil, problem(http.StatusNotFound, "not_found", "The hold has no such export, or it's deleted already.")
	}
	auditHoldExport(ctx, req.HoldId, req.ExportId, nil)
	return api.DeleteHoldExport204Response{}, nil
}

func (s *Server) DownloadHoldExportPart(ctx context.Context, req api.DownloadHoldExportPartRequestObject) (api.DownloadHoldExportPartResponseObject, error) {
	if s.blobs == nil {
		return nil, noExports()
	}
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).HoldExportPart(ctx, db.HoldExportPartParams{EnterpriseID: eid, HoldID: req.HoldId, ID: req.ExportId,
		N: int32(min(req.N, 1<<30))}) // #nosec G115 -- n is at least 1 (the spec) and at most 1<<30 here
	if err != nil {
		return nil, internalError(err)
	}
	if len(rows) == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "The hold has no such part of a finished export.")
	}
	p := rows[0]
	rc, err := s.blobs.Get(ctx, p.Key)
	if errors.Is(err, blobstore.ErrNotFound) {
		return nil, problem(http.StatusNotFound, "not_found", "The part is gone from storage.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	context.AfterFunc(ctx, func() { _ = rc.Close() })
	// Audited as asked for, as an org export's part is.
	stateFrom(ctx).wrote = true
	auditHoldExport(ctx, req.HoldId, req.ExportId, map[string]any{"part": req.N, "size": p.Size, "sha256": p.Sha256})
	sum, _ := hex.DecodeString(p.Sha256)
	name := fmt.Sprintf("hold-%s-export-%s-%04d.tar", req.HoldId.String()[:8], req.ExportId.String()[:8], req.N)
	return api.DownloadHoldExportPart200ApplicationxTarResponse{Body: closingReader{rc}, ContentLength: p.Size,
		Headers: api.DownloadHoldExportPart200ResponseHeaders{ContentDisposition: `attachment; filename="` + name + `"`,
			Digest: "sha-256=" + base64.StdEncoding.EncodeToString(sum)}}, nil
}
