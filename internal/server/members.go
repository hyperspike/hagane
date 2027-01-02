package server

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Org members and repo collaborators. org_members and repo_grants reach the
// permission function, so a change counts everywhere at once. RLS checks
// the permission and the role a writer may give (hagane_org_role_grantable,
// hagane_repo_role_grantable); the handlers ask the same functions first,
// for a 403 that says why.

func orgMemberAPI(r db.ListOrgMembersRow) api.OrgMember {
	return api.OrgMember{Login: r.Login, Kind: api.OrgMemberKind(r.Kind), DisplayName: r.DisplayName, Role: r.Role, Direct: r.Direct}
}

func (s *Server) ListOrgMembers(ctx context.Context, req api.ListOrgMembersRequestObject) (api.ListOrgMembersResponseObject, error) {
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListOrgMembers(ctx, db.ListOrgMembersParams{OrgID: oid, After: after, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.OrgMemberPage{Items: []api.OrgMember{}}
	for i, r := range rows {
		if i == limit {
			page.NextCursor = encodeCursor(rows[limit-1].Login)
			break
		}
		page.Items = append(page.Items, orgMemberAPI(r))
	}
	return api.ListOrgMembers200JSONResponse(page), nil
}

// orgMember is the org's member by login, or 404.
func orgMember(ctx context.Context, oid uuid.UUID, login string) (db.ListOrgMembersRow, error) {
	rows, err := q(ctx).ListOrgMembers(ctx, db.ListOrgMembersParams{OrgID: oid, Login: login, Lim: 1})
	if err != nil {
		return db.ListOrgMembersRow{}, internalError(err)
	}
	if len(rows) == 0 {
		return db.ListOrgMembersRow{}, problem(http.StatusNotFound, "not_found", "The org has no member with that login.")
	}
	return rows[0], nil
}

func (s *Server) GetOrgMember(ctx context.Context, req api.GetOrgMemberRequestObject) (api.GetOrgMemberResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	m, err := orgMember(ctx, oid, req.Login)
	if err != nil {
		return nil, err
	}
	return api.GetOrgMember200JSONResponse(orgMemberAPI(m)), nil
}

// enterprisePrincipal is a live principal of the org's enterprise of one
// of the kinds, by login, or 404.
func enterprisePrincipal(ctx context.Context, oid uuid.UUID, login string, kinds ...string) (uuid.UUID, error) {
	p, err := q(ctx).FindEnterprisePrincipal(ctx, db.FindEnterprisePrincipalParams{OrgID: oid, Login: login, Kinds: kinds})
	if store.NotFound(err) {
		return uuid.Nil, problem(http.StatusNotFound, "not_found", "No user or bot has that login.")
	}
	if err != nil {
		return uuid.Nil, internalError(err)
	}
	return p.ID, nil
}

func badRole(detail string) *Problem {
	return &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: detail,
		Errors: []FieldError{{Field: "role", Message: "not a role you can give here"}}}
}

func lastOwner() *Problem {
	return problem(http.StatusConflict, "last_owner", "The org needs an owner: make someone else one first.")
}

func (s *Server) SetOrgMember(ctx context.Context, req api.SetOrgMemberRequestObject) (api.SetOrgMemberResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	pid, err := enterprisePrincipal(ctx, oid, req.Login, "user", "bot")
	if err != nil {
		return nil, err
	}
	name := "member"
	if req.Body != nil && req.Body.Role != "" {
		name = req.Body.Role
	}
	role, err := q(ctx).FindOrgRole(ctx, db.FindOrgRoleParams{OrgID: oid, Name: name})
	if store.NotFound(err) {
		return nil, badRole("No org role has that name.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	ok, err := q(ctx).OrgRoleGrantable(ctx, db.OrgRoleGrantableParams{OrgID: oid, RoleID: role.ID})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusForbidden, "forbidden", "You can give only a role whose permissions you hold.")
	}
	// Making an owner is an admin grant: it needs a passkey check
	// (docs/design/passkey-admin-approval.md §6).
	if name == "owner" {
		if err := s.requirePasskey(ctx, "required"); err != nil {
			return nil, err
		}
	}
	had, err := q(ctx).ListOrgMembers(ctx, db.ListOrgMembersParams{OrgID: oid, Login: req.Login, Lim: 1})
	if err != nil {
		return nil, internalError(err)
	}
	err = q(ctx).SetOrgMember(ctx, db.SetOrgMemberParams{OrgID: oid, PrincipalID: pid, RoleID: role.ID})
	if store.IsConstraint(err, "org_last_owner") {
		return nil, lastOwner()
	}
	if err != nil {
		return nil, internalError(err)
	}
	stateFrom(ctx).resource = "principal:" + pid.String()
	stateFrom(ctx).detail = map[string]any{"org": req.Org, "login": req.Login, "role": role.Name}
	m, err := orgMember(ctx, oid, req.Login)
	if err != nil {
		return nil, err
	}
	before := ""
	if len(had) > 0 {
		before = had[0].Role
	}
	if err := emitRole(ctx, oid, nil, pid, before, role.Name); err != nil {
		return nil, err
	}
	return api.SetOrgMember200JSONResponse(orgMemberAPI(m)), nil
}

func (s *Server) RemoveOrgMember(ctx context.Context, req api.RemoveOrgMemberRequestObject) (api.RemoveOrgMemberResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	pid, err := enterprisePrincipal(ctx, oid, req.Login, "user", "bot", "agent")
	if err != nil {
		return nil, err
	}
	out, err := q(ctx).RemoveOrgMember(ctx, db.RemoveOrgMemberParams{OrgID: oid, PrincipalID: pid})
	if store.IsConstraint(err, "org_last_owner") {
		return nil, lastOwner()
	}
	if err != nil {
		return nil, internalError(err)
	}
	switch out {
	case "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "You need org.members.write.")
	case "idp_managed":
		return nil, problem(http.StatusConflict, "idp_managed",
			"They are on a team that takes its members from an IdP group; remove them from the group at the IdP.")
	case "not_member":
		// Nothing changed: no audit record for a no-op.
		stateFrom(ctx).replayed = true
	default:
		if err := emitMember(ctx, "member.removed", oid, nil, pid, nil); err != nil {
			return nil, err
		}
	}
	stateFrom(ctx).resource = "principal:" + pid.String()
	stateFrom(ctx).detail = map[string]any{"org": req.Org, "login": req.Login}
	return api.RemoveOrgMember204Response{}, nil
}

// --- collaborators ---

func collaboratorAPI(r db.ListCollaboratorsRow) api.Collaborator {
	return api.Collaborator{Login: r.Login, Kind: api.CollaboratorKind(r.Kind), DisplayName: r.DisplayName, Role: r.Role, Active: r.Active}
}

func (s *Server) ListCollaborators(ctx context.Context, req api.ListCollaboratorsRequestObject) (api.ListCollaboratorsResponseObject, error) {
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	r := s.repoFrom(ctx)
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListCollaborators(ctx, db.ListCollaboratorsParams{RepoID: uuid.MustParse(r.ID), After: after, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.CollaboratorPage{Items: []api.Collaborator{}}
	for i, row := range rows {
		if i == limit {
			page.NextCursor = encodeCursor(rows[limit-1].Login)
			break
		}
		page.Items = append(page.Items, collaboratorAPI(row))
	}
	return api.ListCollaborators200JSONResponse(page), nil
}

func (s *Server) SetCollaborator(ctx context.Context, req api.SetCollaboratorRequestObject) (api.SetCollaboratorResponseObject, error) {
	r := s.repoFrom(ctx)
	rid, oid := uuid.MustParse(r.ID), uuid.MustParse(r.OrgID)
	pid, err := enterprisePrincipal(ctx, oid, req.Login, "user", "bot")
	if err != nil {
		return nil, err
	}
	// A personal repo's org has no members but its owner: anyone of the
	// enterprise may be a collaborator (00074).
	member := r.OwnerUser != nil
	if !member {
		if member, err = q(ctx).IsOrgMember(ctx, db.IsOrgMemberParams{PrincipalID: pid, OrgID: oid}); err != nil {
			return nil, internalError(err)
		}
	}
	if !member {
		return nil, problem(http.StatusConflict, "not_org_member",
			"Collaborators must be members of the repository's org: add them to it (with no teams) first.")
	}
	role, err := q(ctx).FindRepoRole(ctx, db.FindRepoRoleParams{OrgID: oid, Name: req.Body.Role})
	if store.NotFound(err) {
		return nil, badRole("No repo role has that name.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	ok, err := q(ctx).RepoRoleGrantable(ctx, db.RepoRoleGrantableParams{RepoID: rid, RoleID: role.ID})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusForbidden, "forbidden", "You can give only a role whose permissions you hold.")
	}
	had, err := q(ctx).ListCollaborators(ctx, db.ListCollaboratorsParams{RepoID: rid, Login: req.Login, Lim: 1})
	if err != nil {
		return nil, internalError(err)
	}
	if err := q(ctx).SetCollaborator(ctx, db.SetCollaboratorParams{RepoID: rid, PrincipalID: pid, RoleID: role.ID}); err != nil {
		return nil, internalError(err)
	}
	stateFrom(ctx).detail = map[string]any{"login": req.Login, "role": role.Name}
	rows, err := q(ctx).ListCollaborators(ctx, db.ListCollaboratorsParams{RepoID: rid, Login: req.Login, Lim: 1})
	if err != nil {
		return nil, internalError(err)
	}
	if len(rows) == 0 {
		return nil, problem(http.StatusInternalServerError, "internal", "the collaborator was not set")
	}
	before := ""
	if len(had) > 0 {
		before = had[0].Role
	}
	if err := emitRole(ctx, oid, &rid, pid, before, role.Name); err != nil {
		return nil, err
	}
	return api.SetCollaborator200JSONResponse(collaboratorAPI(rows[0])), nil
}

func (s *Server) RemoveCollaborator(ctx context.Context, req api.RemoveCollaboratorRequestObject) (api.RemoveCollaboratorResponseObject, error) {
	r := s.repoFrom(ctx)
	rid, oid := uuid.MustParse(r.ID), uuid.MustParse(r.OrgID)
	pid, err := enterprisePrincipal(ctx, oid, req.Login, "user", "bot", "agent")
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).RemoveCollaborator(ctx, db.RemoveCollaboratorParams{RepoID: rid, PrincipalID: pid})
	if err != nil {
		return nil, internalError(err)
	}
	if n > 0 {
		if err := emitMember(ctx, "member.removed", oid, &rid, pid, nil); err != nil {
			return nil, err
		}
	}
	stateFrom(ctx).detail = map[string]any{"login": req.Login}
	return api.RemoveCollaborator204Response{}, nil
}
