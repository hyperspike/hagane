package server

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Teams. The authorize middleware has checked the org permission; these
// look the team up in the org (RLS shows the tenant's teams) and act on it.
// A team's members and repo roles reach the permission function, so they
// count everywhere at once: the API, RLS and gitdb's AuthzProvider.

// orgID is the org's id; authorize has already found it.
func orgID(ctx context.Context, login string) (uuid.UUID, error) {
	org, err := q(ctx).AuthorizeOrg(ctx, login)
	if err != nil {
		return uuid.Nil, internalError(err)
	}
	return org.OrgID, nil
}

// team is the org's live team by slug, or 404.
func team(ctx context.Context, org, slug string) (db.ListTeamsRow, error) {
	oid, err := orgID(ctx, org)
	if err != nil {
		return db.ListTeamsRow{}, err
	}
	rows, err := q(ctx).ListTeams(ctx, db.ListTeamsParams{OrgID: oid, Slug: slug, After: "", Lim: 1})
	if err != nil {
		return db.ListTeamsRow{}, internalError(err)
	}
	if len(rows) == 0 {
		return db.ListTeamsRow{}, notFound()
	}
	return rows[0], nil
}

func teamAPI(t db.ListTeamsRow) api.Team {
	out := api.Team{Id: t.ID, Org: t.OrgLogin, Slug: t.Slug, Parent: t.ParentSlug, Name: t.Name, Description: t.Description,
		MembersCount: int(t.MembersCount), CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt}
	if t.IdpGroupID != uuid.Nil {
		out.IdpGroup = api.IdpGroup{Id: t.IdpGroupID, DisplayName: t.GroupName, Idp: t.GroupIdp, MembersCount: int(t.GroupMembersCount)}
	}
	return out
}

// reread is the team as a write left it.
func reread(ctx context.Context, org string, t db.ListTeamsRow) (api.Team, error) {
	n, err := team(ctx, org, t.Slug)
	if err != nil {
		return api.Team{}, err
	}
	return teamAPI(n), nil
}

func audited(ctx context.Context, t db.ListTeamsRow) {
	stateFrom(ctx).resource = "team:" + t.ID.String()
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// slugFor is the default slug: the name, lowercased, other runs as one -.
func slugFor(name string) string {
	s := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(s) > 63 {
		s = strings.TrimRight(s[:63], "-")
	}
	return s
}

func (s *Server) ListTeams(ctx context.Context, req api.ListTeamsRequestObject) (api.ListTeamsResponseObject, error) {
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListTeams(ctx, db.ListTeamsParams{OrgID: oid, After: after, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.TeamPage{Items: []api.Team{}}
	for i, r := range rows {
		if i == limit {
			page.NextCursor = encodeCursor(rows[limit-1].Slug)
			break
		}
		page.Items = append(page.Items, teamAPI(r))
	}
	return api.ListTeams200JSONResponse(page), nil
}

func (s *Server) CreateTeam(ctx context.Context, req api.CreateTeamRequestObject) (api.CreateTeamResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b := req.Body
	slug := b.Slug
	if slug == "" {
		if slug = slugFor(b.Name); slug == "" {
			return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "The name gives no slug; give one.",
				Errors: []FieldError{{Field: "slug", Message: "required when the name has no letters or digits"}}}
		}
	}
	var parent *uuid.UUID
	if b.Parent != "" {
		pt, err := parentTeam(ctx, req.Org, b.Parent)
		if err != nil {
			return nil, err
		}
		parent = &pt
	}
	_, err = q(ctx).CreateTeam(ctx, db.CreateTeamParams{OrgID: oid, Slug: slug, Name: b.Name, Description: b.Description,
		ParentID: parent, Now: s.now()})
	if store.IsUniqueViolation(err, "teams_live_slug") {
		return nil, problem(http.StatusConflict, "slug_taken", "The org has a team with that slug.")
	}
	if err != nil {
		return nil, nestError(err)
	}
	t, err := team(ctx, req.Org, slug)
	if err != nil {
		return nil, err
	}
	audited(ctx, t)
	return api.CreateTeam201JSONResponse(teamAPI(t)), nil
}

func (s *Server) GetTeam(ctx context.Context, req api.GetTeamRequestObject) (api.GetTeamResponseObject, error) {
	t, err := team(ctx, req.Org, req.Team)
	if err != nil {
		return nil, err
	}
	return api.GetTeam200JSONResponse(teamAPI(t)), nil
}

func (s *Server) UpdateTeam(ctx context.Context, req api.UpdateTeamRequestObject) (api.UpdateTeamResponseObject, error) {
	t, err := team(ctx, req.Org, req.Team)
	if err != nil {
		return nil, err
	}
	if p := req.Body.Parent; p != nil {
		// Moving a team changes its members' access: the owners' alone.
		org, err := q(ctx).AuthorizeOrg(ctx, req.Org)
		if err != nil {
			return nil, internalError(err)
		}
		if !hasPerm(org.Effective, "org.teams.write") {
			return nil, problem(http.StatusForbidden, "forbidden", "Moving a team takes org.teams.write.")
		}
		var parent *uuid.UUID
		if *p != "" {
			pt, err := parentTeam(ctx, req.Org, *p)
			if err != nil {
				return nil, err
			}
			parent = &pt
		}
		if err := q(ctx).SetTeamParent(ctx, db.SetTeamParentParams{ID: t.ID, ParentID: parent, Now: s.now()}); err != nil {
			return nil, nestError(err)
		}
	}
	if req.Body.Name != nil || req.Body.Description != nil {
		if _, err := q(ctx).UpdateTeam(ctx, db.UpdateTeamParams{ID: t.ID, Name: req.Body.Name, Description: req.Body.Description, Now: s.now()}); err != nil {
			return nil, internalError(err)
		}
	}
	audited(ctx, t)
	out, err := reread(ctx, req.Org, t)
	if err != nil {
		return nil, err
	}
	return api.UpdateTeam200JSONResponse(out), nil
}

func (s *Server) DeleteTeam(ctx context.Context, req api.DeleteTeamRequestObject) (api.DeleteTeamResponseObject, error) {
	t, err := team(ctx, req.Org, req.Team)
	if err != nil {
		return nil, err
	}
	if err := q(ctx).DeleteTeam(ctx, db.DeleteTeamParams{ID: t.ID, Now: s.now()}); err != nil {
		if store.IsConstraint(err, "teams_children") {
			return nil, problem(http.StatusConflict, "has_children", "The team has child teams; move or delete them first.")
		}
		return nil, internalError(err)
	}
	audited(ctx, t)
	return api.DeleteTeam204Response{}, nil
}

func (s *Server) ListTeamMembers(ctx context.Context, req api.ListTeamMembersRequestObject) (api.ListTeamMembersResponseObject, error) {
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	t, err := team(ctx, req.Org, req.Team)
	if err != nil {
		return nil, err
	}
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListTeamMembers(ctx, db.ListTeamMembersParams{TeamID: t.ID, After: after, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.TeamMemberPage{Items: []api.TeamMember{}}
	for i, r := range rows {
		if i == limit {
			page.NextCursor = encodeCursor(rows[limit-1].Login)
			break
		}
		page.Items = append(page.Items, api.TeamMember{Login: r.Login, Kind: api.TeamMemberKind(r.Kind), DisplayName: r.DisplayName,
			Role: api.TeamRole(r.Role)})
	}
	return api.ListTeamMembers200JSONResponse(page), nil
}

// member is a team whose members are its own (not an IdP group's), and the
// enterprise's user or bot login names.
func member(ctx context.Context, org, slug, login string) (db.ListTeamsRow, uuid.UUID, error) {
	t, err := team(ctx, org, slug)
	if err != nil {
		return t, uuid.Nil, err
	}
	if t.IdpGroupID != uuid.Nil {
		return t, uuid.Nil, problem(http.StatusConflict, "idp_managed",
			"The team takes its members from an IdP group; change the group, or unlink it.")
	}
	pid, err := q(ctx).FindTeamCandidate(ctx, db.FindTeamCandidateParams{TeamID: t.ID, Login: login})
	if store.NotFound(err) {
		return t, uuid.Nil, problem(http.StatusNotFound, "not_found", "No user or bot has that login.")
	}
	if err != nil {
		return t, uuid.Nil, internalError(err)
	}
	return t, pid, nil
}

// emitTeam queues a team_member.* event about pid on org's team t.
func emitTeam(ctx context.Context, typ, org string, t db.ListTeamsRow, pid uuid.UUID, more map[string]any) error {
	oid, err := orgID(ctx, org)
	if err != nil {
		return err
	}
	payload := map[string]any{"team": map[string]any{"id": t.ID, "slug": t.Slug, "name": t.Name}}
	for k, v := range more {
		payload[k] = v
	}
	return emitMember(ctx, typ, oid, nil, pid, payload)
}

func (s *Server) AddTeamMember(ctx context.Context, req api.AddTeamMemberRequestObject) (api.AddTeamMemberResponseObject, error) {
	t, pid, err := member(ctx, req.Org, req.Team, req.Login)
	if err != nil {
		return nil, err
	}
	role := api.Member
	if req.Body != nil && req.Body.Role != "" {
		role = req.Body.Role
	}
	added, err := q(ctx).AddTeamMember(ctx, db.AddTeamMemberParams{TeamID: t.ID, PrincipalID: pid, Role: string(role)})
	if err != nil {
		return nil, internalError(err)
	}
	if added {
		if err := emitTeam(ctx, "team_member.added", req.Org, t, pid, map[string]any{"role": role}); err != nil {
			return nil, err
		}
	}
	audited(ctx, t)
	// Who, so a restore can replay it (docs/design/backup-restore.md §5).
	stateFrom(ctx).detail = map[string]any{"principal": pid, "login": req.Login, "role": role}
	return api.AddTeamMember204Response{}, nil
}

func (s *Server) RemoveTeamMember(ctx context.Context, req api.RemoveTeamMemberRequestObject) (api.RemoveTeamMemberResponseObject, error) {
	t, pid, err := member(ctx, req.Org, req.Team, req.Login)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).RemoveTeamMember(ctx, db.RemoveTeamMemberParams{TeamID: t.ID, PrincipalID: pid})
	if err != nil {
		return nil, internalError(err)
	}
	if n > 0 {
		if err := emitTeam(ctx, "team_member.removed", req.Org, t, pid, nil); err != nil {
			return nil, err
		}
	}
	audited(ctx, t)
	stateFrom(ctx).detail = map[string]any{"principal": pid, "login": req.Login}
	return api.RemoveTeamMember204Response{}, nil
}

func (s *Server) ListTeamRepositories(ctx context.Context, req api.ListTeamRepositoriesRequestObject) (api.ListTeamRepositoriesResponseObject, error) {
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	t, err := team(ctx, req.Org, req.Team)
	if err != nil {
		return nil, err
	}
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListTeamRepos(ctx, db.ListTeamReposParams{TeamID: t.ID, After: after, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.TeamRepositoryPage{Items: []api.TeamRepository{}}
	for i, r := range rows {
		if i == limit {
			page.NextCursor = encodeCursor(rows[limit-1].Name)
			break
		}
		page.Items = append(page.Items, api.TeamRepository{Repository: r.Name, Role: r.Role})
	}
	return api.ListTeamRepositories200JSONResponse(page), nil
}

// teamRepo is the team and the org's live repo by name.
func teamRepo(ctx context.Context, org, slug, name string) (db.ListTeamsRow, uuid.UUID, uuid.UUID, error) {
	t, err := team(ctx, org, slug)
	if err != nil {
		return t, uuid.Nil, uuid.Nil, err
	}
	oid, err := orgID(ctx, org)
	if err != nil {
		return t, uuid.Nil, uuid.Nil, err
	}
	rid, err := q(ctx).FindOrgRepo(ctx, db.FindOrgRepoParams{OrgID: oid, Name: name})
	if store.NotFound(err) {
		return t, oid, uuid.Nil, problem(http.StatusNotFound, "not_found", "The org has no repository by that name.")
	}
	if err != nil {
		return t, oid, uuid.Nil, internalError(err)
	}
	return t, oid, rid, nil
}

func (s *Server) SetTeamRepository(ctx context.Context, req api.SetTeamRepositoryRequestObject) (api.SetTeamRepositoryResponseObject, error) {
	t, oid, rid, err := teamRepo(ctx, req.Org, req.Team, req.Repo)
	if err != nil {
		return nil, err
	}
	role, err := q(ctx).FindRepoRole(ctx, db.FindRepoRoleParams{OrgID: oid, Name: req.Body.Role})
	if store.NotFound(err) {
		return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "No repo role has that name.",
			Errors: []FieldError{{Field: "role", Message: "not a repo role"}}}
	}
	if err != nil {
		return nil, internalError(err)
	}
	if err := q(ctx).SetTeamRepo(ctx, db.SetTeamRepoParams{TeamID: t.ID, RepoID: rid, RoleID: role.ID}); err != nil {
		return nil, internalError(err)
	}
	audited(ctx, t)
	return api.SetTeamRepository200JSONResponse{Repository: req.Repo, Role: role.Name}, nil
}

func (s *Server) RemoveTeamRepository(ctx context.Context, req api.RemoveTeamRepositoryRequestObject) (api.RemoveTeamRepositoryResponseObject, error) {
	t, _, rid, err := teamRepo(ctx, req.Org, req.Team, req.Repo)
	if err != nil {
		return nil, err
	}
	if err := q(ctx).RemoveTeamRepo(ctx, db.RemoveTeamRepoParams{TeamID: t.ID, RepoID: rid}); err != nil {
		return nil, internalError(err)
	}
	audited(ctx, t)
	return api.RemoveTeamRepository204Response{}, nil
}

func (s *Server) LinkTeamIdpGroup(ctx context.Context, req api.LinkTeamIdpGroupRequestObject) (api.LinkTeamIdpGroupResponseObject, error) {
	t, err := team(ctx, req.Org, req.Team)
	if err != nil {
		return nil, err
	}
	_, err = q(ctx).LinkTeamGroup(ctx, db.LinkTeamGroupParams{TeamID: t.ID, GroupID: req.Body.GroupId, Now: s.now()})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise has no IdP group with that id.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	// The group's members replace the team's own: keep no stale list to
	// come back if the group is unlinked.
	if err := q(ctx).ClearTeamMembers(ctx, t.ID); err != nil {
		return nil, internalError(err)
	}
	audited(ctx, t)
	out, err := reread(ctx, req.Org, t)
	if err != nil {
		return nil, err
	}
	return api.LinkTeamIdpGroup200JSONResponse(out), nil
}

func (s *Server) UnlinkTeamIdpGroup(ctx context.Context, req api.UnlinkTeamIdpGroupRequestObject) (api.UnlinkTeamIdpGroupResponseObject, error) {
	t, err := team(ctx, req.Org, req.Team)
	if err != nil {
		return nil, err
	}
	if err := q(ctx).UnlinkTeamGroup(ctx, db.UnlinkTeamGroupParams{TeamID: t.ID, Now: s.now()}); err != nil {
		return nil, internalError(err)
	}
	audited(ctx, t)
	out, err := reread(ctx, req.Org, t)
	if err != nil {
		return nil, err
	}
	return api.UnlinkTeamIdpGroup200JSONResponse(out), nil
}

func (s *Server) ListOrgIdpGroups(ctx context.Context, req api.ListOrgIdpGroupsRequestObject) (api.ListOrgIdpGroupsResponseObject, error) {
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	afterName, afterID, _ := strings.Cut(after, "\x00")
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListIdpGroups(ctx, db.ListIdpGroupsParams{OrgID: oid, AfterName: afterName, AfterID: afterID, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.IdpGroupPage{Items: []api.IdpGroup{}}
	for i, r := range rows {
		if i == limit {
			last := rows[limit-1]
			page.NextCursor = encodeCursor(last.DisplayName + "\x00" + last.ID.String())
			break
		}
		page.Items = append(page.Items, api.IdpGroup{Id: r.ID, DisplayName: r.DisplayName, Idp: r.Idp, MembersCount: int(r.MembersCount)})
	}
	return api.ListOrgIdpGroups200JSONResponse(page), nil
}

// parentTeam is the org's live team by slug, to nest another under; 400 when
// there is none.
func parentTeam(ctx context.Context, org, slug string) (uuid.UUID, error) {
	t, err := team(ctx, org, slug)
	if err != nil {
		var p *Problem
		if errors.As(err, &p) && p.Status == http.StatusNotFound {
			return uuid.Nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "The org has no team by that slug.",
				Errors: []FieldError{{Field: "parent", Message: "not a team of the org"}}}
		}
		return uuid.Nil, err
	}
	return t.ID, nil
}

// nestError is hagane_teams_nest's refusal, or err.
func nestError(err error) error {
	switch {
	case store.IsConstraint(err, "teams_parent_cycle"):
		return problem(http.StatusConflict, "cycle", "A team can't be below itself.")
	case store.IsConstraint(err, "teams_parent_depth"):
		return problem(http.StatusConflict, "too_deep", "Teams nest at most 8 deep.")
	case store.IsConstraint(err, "teams_parent_org"):
		return problem(http.StatusConflict, "no_parent", "The parent isn't a live team of the org.")
	}
	return internalError(err)
}
