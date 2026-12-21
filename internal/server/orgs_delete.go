package server

import (
	"context"
	"net/http"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Deleting and restoring orgs (00024). A deleted org, with what went with
// it, is unreachable; the enterprise's owners may restore it until its
// retention passes, and then the purge worker erases it.

func (s *Server) DeleteOrganization(ctx context.Context, req api.DeleteOrganizationRequestObject) (api.DeleteOrganizationResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	ok, err := q(ctx).DeleteOrg(ctx, db.DeleteOrgParams{OrgID: oid, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the org's owners delete it.")
	}
	st := stateFrom(ctx)
	st.resource = "org:" + req.Org
	st.detail = map[string]any{"org": req.Org}
	return api.DeleteOrganization204Response{}, nil
}

func (s *Server) ListDeletedOrgs(ctx context.Context, req api.ListDeletedOrgsRequestObject) (api.ListDeletedOrgsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ListDeletedOrgs(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.DeletedOrgPage{Items: []api.DeletedOrg{}}
	for _, r := range rows {
		page.Items = append(page.Items, api.DeletedOrg{Login: r.Login, Name: r.Name, DeletedAt: r.DeletedAt,
			PurgeAfter: r.PurgeAfter, Repos: int(r.Repos)})
	}
	return api.ListDeletedOrgs200JSONResponse(page), nil
}

func (s *Server) RestoreOrganization(ctx context.Context, req api.RestoreOrganizationRequestObject) (api.RestoreOrganizationResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	r, err := q(ctx).RestoreOrg(ctx, db.RestoreOrgParams{EnterpriseID: eid, Org: req.DeletedOrg, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	switch r.Problem {
	case "":
	case "not_found":
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise has no deleted org by that name.")
	case "expired":
		return nil, problem(http.StatusConflict, "expired", "The org's retention has passed: it is being purged.")
	default:
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners restore orgs.")
	}
	st := stateFrom(ctx)
	st.resource = "org:" + req.DeletedOrg
	st.detail = map[string]any{"org": req.DeletedOrg, "org_id": r.OrgID}
	return api.RestoreOrganization204Response{}, nil
}
