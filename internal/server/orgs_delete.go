package server

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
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
	st.resource, st.orgID = "org:"+req.Org, oid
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
	st.resource, st.orgID = "org:"+req.DeletedOrg, r.OrgID
	st.detail = map[string]any{"org": req.DeletedOrg, "org_id": r.OrgID}
	return api.RestoreOrganization204Response{}, nil
}

// CreateOrganization makes an org in the enterprise, owned by the caller,
// then in gitdb. A gitdb failure undoes Hagane's row (the transaction
// rolls back); a retry finds gitdb's org there and goes on.
func (s *Server) CreateOrganization(ctx context.Context, req api.CreateOrganizationRequestObject) (api.CreateOrganizationResponseObject, error) {
	p := principalFrom(ctx)
	if p == nil {
		return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	// A user, or an enterprise's own bot (forge-operator's): an org's bots
	// belong to it, and the database refuses them (00626).
	if p.Kind != "user" && p.Kind != "bot" {
		return nil, problem(http.StatusForbidden, "forbidden", "Only users and the enterprise's bots own orgs.")
	}
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	id, err := q(ctx).CreateOrg(ctx, db.CreateOrgParams{EnterpriseID: eid, Login: b.Login, Name: strings.TrimSpace(b.Name), At: s.now()})
	switch {
	case store.IsUniqueViolation(err, ""):
		return nil, problem(http.StatusConflict, "name_taken", "The name "+b.Login+" is taken.")
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "forbidden", "You need enterprise.orgs.create.")
	case err != nil:
		return nil, internalError(err)
	}
	if err := s.git.CreateOrg(AsService(ctx), strings.ToLower(b.Login)); err != nil {
		return nil, gitError(err)
	}
	o, err := q(ctx).GetOrg(ctx, id)
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.org, st.detail = "org:"+o.Login, o.Login, map[string]any{"org_id": o.ID, "login": o.Login, "name": o.Name}
	held, err := q(ctx).MyOrgPerms(ctx, o.ID)
	if err != nil {
		return nil, internalError(err)
	}
	perms := []string{}
	for _, p := range held {
		if specmeta.Permissions[p] == "org" && !slices.Contains(perms, p) {
			perms = append(perms, p)
		}
	}
	slices.Sort(perms)
	return api.CreateOrganization201JSONResponse{Id: o.ID, Login: o.Login, Name: o.Name, CreatedAt: o.CreatedAt, ViewerPermissions: perms}, nil
}
