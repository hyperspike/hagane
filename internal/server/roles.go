package server

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Custom roles. A role is a set of the catalogue's permissions; the
// enterprise's own are repo or org roles and are given exactly as built-in
// ones are. RLS lets only the enterprise's owners (enterprise.roles.write)
// write them, and the database's triggers keep a custom name from
// shadowing a built-in one and tell gitdb when a role changes.

// enterpriseID is the caller's enterprise by slug; authorize found it.
func enterpriseID(ctx context.Context, slug string) (uuid.UUID, error) {
	e, err := q(ctx).AuthorizeEnterprise(ctx, slug)
	if err != nil {
		return uuid.Nil, internalError(err)
	}
	return e.EnterpriseID, nil
}

func roleAPI(r db.ListRolesRow) api.Role {
	return api.Role{Level: api.RoleLevel(r.Level), Name: r.Name, Description: r.Description, Builtin: r.Builtin,
		Permissions: r.Permissions, RepoRole: r.RepoRole}
}

// role is the enterprise's role at level by name, or 404.
func role(ctx context.Context, eid uuid.UUID, level, name string) (db.ListRolesRow, error) {
	rows, err := q(ctx).ListRoles(ctx, db.ListRolesParams{EnterpriseID: eid, Level: level, Name: name, Lim: 1})
	if err != nil {
		return db.ListRolesRow{}, internalError(err)
	}
	if len(rows) == 0 {
		return db.ListRolesRow{}, problem(http.StatusNotFound, "not_found", "The enterprise has no role by that name at that level.")
	}
	return rows[0], nil
}

// rolePerms checks perms are the catalogue's, of the level's resource
// kind, and returns them sorted without repeats.
func rolePerms(level string, perms []string) ([]string, error) {
	var bad []FieldError
	for _, p := range perms {
		if specmeta.Permissions[p] != level {
			bad = append(bad, FieldError{Field: "permissions", Message: p + " is not a " + level + " permission in the catalogue"})
		}
	}
	if len(bad) > 0 {
		return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request",
			Detail: "A " + level + " role holds only " + level + " permissions from the catalogue.", Errors: bad}
	}
	out := slices.Clone(perms)
	slices.Sort(out)
	return slices.Compact(out), nil
}

// carriedRole is the repo role an org role carries, by name; nil for "".
func carriedRole(ctx context.Context, eid uuid.UUID, level, name string) (*uuid.UUID, error) {
	if name == "" {
		return nil, nil
	}
	bad := &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "Only an org role carries a repo role, and it must be one.",
		Errors: []FieldError{{Field: "repo_role", Message: "not a repo role of the enterprise"}}}
	if level != "org" {
		return nil, bad
	}
	id, err := q(ctx).FindRole(ctx, db.FindRoleParams{Level: "repo", Name: name, EnterpriseID: eid})
	if store.NotFound(err) {
		return nil, bad
	}
	if err != nil {
		return nil, internalError(err)
	}
	return &id, nil
}

func (s *Server) ListRoles(ctx context.Context, req api.ListRolesRequestObject) (api.ListRolesResponseObject, error) {
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	afterLevel, afterName, _ := strings.Cut(after, "\x00")
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListRoles(ctx, db.ListRolesParams{EnterpriseID: eid, Level: string(req.Params.Level),
		AfterLevel: afterLevel, AfterName: afterName, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.RolePage{Items: []api.Role{}}
	for i, r := range rows {
		if i == limit {
			last := rows[limit-1]
			page.NextCursor = encodeCursor(last.Level + "\x00" + last.Name)
			break
		}
		page.Items = append(page.Items, roleAPI(r))
	}
	return api.ListRoles200JSONResponse(page), nil
}

func (s *Server) GetRole(ctx context.Context, req api.GetRoleRequestObject) (api.GetRoleResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	r, err := role(ctx, eid, string(req.Level), req.Role)
	if err != nil {
		return nil, err
	}
	return api.GetRole200JSONResponse(roleAPI(r)), nil
}

func (s *Server) CreateRole(ctx context.Context, req api.CreateRoleRequestObject) (api.CreateRoleResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	level := string(b.Level)
	perms, err := rolePerms(level, b.Permissions)
	if err != nil {
		return nil, err
	}
	carried, err := carriedRole(ctx, eid, level, b.RepoRole)
	if err != nil {
		return nil, err
	}
	id, err := q(ctx).CreateRole(ctx, db.CreateRoleParams{EnterpriseID: &eid, Level: level, Name: b.Name, Description: b.Description,
		RepoRoleID: carried})
	if store.IsUniqueViolation(err, "roles_name") || store.IsUniqueViolation(err, "roles_builtin_name") {
		return nil, problem(http.StatusConflict, "name_taken", "A role at that level has that name already.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	if err := q(ctx).AddRolePermissions(ctx, db.AddRolePermissionsParams{RoleID: id, Permissions: perms}); err != nil {
		return nil, internalError(err)
	}
	stateFrom(ctx).resource = "role:" + id.String()
	stateFrom(ctx).detail = map[string]any{"level": level, "name": b.Name, "permissions": perms, "repo_role": b.RepoRole}
	r, err := role(ctx, eid, level, b.Name)
	if err != nil {
		return nil, err
	}
	return api.CreateRole201JSONResponse(roleAPI(r)), nil
}

// customRole is the enterprise's own role, or 404, or 409 for a built-in.
func customRole(ctx context.Context, slug string, level api.RoleLevel, name string) (uuid.UUID, db.ListRolesRow, error) {
	eid, err := enterpriseID(ctx, slug)
	if err != nil {
		return eid, db.ListRolesRow{}, err
	}
	r, err := role(ctx, eid, string(level), name)
	if err != nil {
		return eid, r, err
	}
	if r.Builtin {
		return eid, r, problem(http.StatusConflict, "builtin", "Built-in roles come from the spec; they can't be changed here.")
	}
	return eid, r, nil
}

func (s *Server) UpdateRole(ctx context.Context, req api.UpdateRoleRequestObject) (api.UpdateRoleResponseObject, error) {
	eid, r, err := customRole(ctx, req.Enterprise, req.Level, req.Role)
	if err != nil {
		return nil, err
	}
	b := req.Body
	detail := map[string]any{"level": r.Level, "name": r.Name}
	if b.Permissions != nil {
		perms, err := rolePerms(r.Level, *b.Permissions)
		if err != nil {
			return nil, err
		}
		if err := q(ctx).ClearRolePermissions(ctx, r.ID); err != nil {
			return nil, internalError(err)
		}
		if err := q(ctx).AddRolePermissions(ctx, db.AddRolePermissionsParams{RoleID: r.ID, Permissions: perms}); err != nil {
			return nil, internalError(err)
		}
		detail["permissions"], detail["was"] = perms, r.Permissions
	}
	arg := db.UpdateRoleParams{ID: r.ID, Description: b.Description}
	if b.RepoRole != nil {
		carried, err := carriedRole(ctx, eid, r.Level, *b.RepoRole)
		if err != nil {
			return nil, err
		}
		arg.SetRepoRole, arg.RepoRoleID = true, carried
		detail["repo_role"] = *b.RepoRole
	}
	if err := q(ctx).UpdateRole(ctx, arg); err != nil {
		return nil, internalError(err)
	}
	stateFrom(ctx).resource = "role:" + r.ID.String()
	stateFrom(ctx).detail = detail
	n, err := role(ctx, eid, r.Level, r.Name)
	if err != nil {
		return nil, err
	}
	return api.UpdateRole200JSONResponse(roleAPI(n)), nil
}

func (s *Server) DeleteRole(ctx context.Context, req api.DeleteRoleRequestObject) (api.DeleteRoleResponseObject, error) {
	_, r, err := customRole(ctx, req.Enterprise, req.Level, req.Role)
	if err != nil {
		return nil, err
	}
	err = q(ctx).DeleteRole(ctx, r.ID)
	if store.IsCode(err, "23503") {
		return nil, problem(http.StatusConflict, "in_use", "Someone holds the role, or an org role carries it: take it away first.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	stateFrom(ctx).resource = "role:" + r.ID.String()
	stateFrom(ctx).detail = map[string]any{"level": r.Level, "name": r.Name, "permissions": r.Permissions}
	return api.DeleteRole204Response{}, nil
}
