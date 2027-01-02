package server

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Projects (00156, docs/design/planning.md §4): GitHub's Projects, an
// org's or a user's. authorize finds the project of a /projects/{owner}/
// {project_number} path, and what the request may do on it; the policies
// decide the rest, an item needing its issue's read as well.

// projectRow is the project authorize found.
type projectRow struct {
	ID, OrgID uuid.UUID
}

func projectFrom(ctx context.Context) *projectRow {
	p, _ := ctx.Value(projectKey).(*projectRow)
	return p
}

// project is a project as GetProject reads it.
type project = db.GetProjectRow

// theProject is the request's project, read again under the policies.
func theProject(ctx context.Context) (project, error) {
	pr := projectFrom(ctx)
	if pr == nil {
		return project{}, notFound()
	}
	j, err := q(ctx).GetProject(ctx, pr.ID)
	if store.NotFound(err) {
		return j, notFound()
	}
	if err != nil {
		return j, internalError(err)
	}
	return j, nil
}

// projectPerms are the project.* ones of perms.
func projectPerms(perms []string) []string {
	out := []string{}
	for _, p := range perms {
		if strings.HasPrefix(p, "project.") {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func projectAPI(j project, by map[uuid.UUID]api.PrincipalRef, perms []string) api.Project {
	kind := api.ProjectOwnerOrg
	if j.Personal {
		kind = api.ProjectOwnerUser
	}
	out := api.Project{Id: j.ID, Number: j.Number, Owner: api.ProjectOwner{Login: j.OwnerLogin, Kind: kind}, Title: j.Title,
		ShortDescription: j.ShortDescription, Public: j.Public, Closed: j.ClosedAt != nil, BaseRole: api.ProjectBaseRole(j.BaseRole),
		Creator: refOf(by, j.CreatorID), CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt, ViewerPermissions: projectPerms(perms)}
	if j.Personal {
		out.BaseRole = api.ProjectBaseNone
	}
	if j.ClosedAt != nil {
		out.ClosedAt = *j.ClosedAt
	}
	return out
}

// projectsAPI renders projects, with what the request may do on each.
func projectsAPI(ctx context.Context, js []project) ([]api.Project, error) {
	out := make([]api.Project, 0, len(js))
	if len(js) == 0 {
		return out, nil
	}
	ids, who := make([]uuid.UUID, len(js)), idSet{}
	for i, j := range js {
		ids[i] = j.ID
		who.add(j.CreatorID)
	}
	rows, err := q(ctx).ProjectPermsOf(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	perms := map[uuid.UUID][]string{}
	for _, r := range rows {
		perms[r.ProjectID] = r.Perms
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	for _, j := range js {
		out = append(out, projectAPI(j, by, perms[j.ID]))
	}
	return out, nil
}

func oneProjectAPI(ctx context.Context, j project) (api.Project, error) {
	out, err := projectsAPI(ctx, []project{j})
	if err != nil {
		return api.Project{}, err
	}
	return out[0], nil
}

// projectAudited names the project the request changed, for its audit
// record. A title isn't kept: the log's readers needn't read the project.
func projectAudited(ctx context.Context, j project, detail map[string]any) {
	st := stateFrom(ctx)
	if detail == nil {
		detail = map[string]any{}
	}
	detail["number"] = j.Number
	detail["owner"] = j.OwnerLogin
	st.orgID, st.resource, st.detail = j.OrgID, "project:"+j.ID.String(), detail
}

// --- events ---

// projectRef is how an event names a project.
func projectRef(j project) map[string]any {
	kind := "org"
	if j.Personal {
		kind = "user"
	}
	return map[string]any{"id": j.ID, "number": j.Number, "title": j.Title, "short_description": j.ShortDescription,
		"public": j.Public, "closed_at": j.ClosedAt, "created_at": j.CreatedAt, "updated_at": j.UpdatedAt,
		"creator_id": j.CreatorID, "owner": map[string]any{"login": j.OwnerLogin, "kind": kind}}
}

// emitProject queues an event about project j, read by its readers. A
// change made from another enterprise (none can be) sends none.
func emitProject(ctx context.Context, j project, typ string, more map[string]any) {
	payload := map[string]any{"project": projectRef(j)}
	for k, v := range more {
		payload[k] = v
	}
	st := stateFrom(ctx)
	st.events = append(st.events, outEvent{typ: typ, perm: "project.read", payload: payload,
		project: &projectEvent{id: j.ID, org: j.OrgID, enterprise: j.EnterpriseID}})
}

// itemIssue is what an item's event says of its issue: nothing a reader
// of the project and the issue can't read.
type itemIssue struct {
	id, repo     uuid.UUID
	enterprise   uuid.UUID
	number       int64
	owner, name  string
	pull, secret bool
}

// emitItem queues an event about item it. One of an issue's is read by
// those who read the project and the issue both, so the issue's repo and
// its permission come with it; a draft's, by the project's readers. An
// item of an issue of another enterprise's public repo sends none: no hook
// of that enterprise is told about this one's project.
func emitItem(ctx context.Context, j project, it db.ProjectItem, is *itemIssue, typ string, more map[string]any) {
	item := map[string]any{"id": it.ID, "content_type": "DraftIssue", "archived_at": it.ArchivedAt, "created_at": it.CreatedAt,
		"updated_at": it.UpdatedAt, "creator_id": it.CreatorID}
	payload := map[string]any{"project": map[string]any{"id": j.ID, "number": j.Number, "owner": map[string]any{"login": j.OwnerLogin}},
		"item": item}
	ev := &projectEvent{id: j.ID, org: j.OrgID, enterprise: j.EnterpriseID}
	perm := "project.read"
	if is != nil {
		if is.enterprise != j.EnterpriseID {
			return
		}
		item["content_type"] = "Issue"
		perm = issuePerm(is.secret)
		if is.pull {
			item["content_type"], perm = "PullRequest", "repo.pulls.read"
		}
		item["content_id"] = is.id
		// Under "issue", as every event about an issue has it, so making
		// it confidential hides this too (hagane_hide_issue_events).
		payload["issue"] = map[string]any{"id": is.id, "number": is.number, "pull_request": is.pull,
			"repository": map[string]any{"id": is.repo, "full_name": is.owner + "/" + is.name}}
		ev.repo = &is.repo
	}
	for k, v := range more {
		payload[k] = v
	}
	st := stateFrom(ctx)
	st.events = append(st.events, outEvent{typ: typ, perm: perm, payload: payload, project: ev})
}

// --- owners ---

func ownerState(s string) string {
	if s == "" {
		return "open"
	}
	return s
}

func (s *Server) listProjects(ctx context.Context, oid uuid.UUID, state string, cursor api.CursorParam, limit api.LimitParam) (api.ProjectPage, error) {
	return pageProjects(ctx, cursor, limit, func(before int64, lim int32) ([]project, error) {
		rows, err := q(ctx).ListOwnerProjects(ctx, db.ListOwnerProjectsParams{OrgID: oid, State: state, Before: before, Lim: lim})
		js := make([]project, 0, len(rows))
		for _, r := range rows {
			js = append(js, project(r))
		}
		return js, err
	})
}

// pageProjects reads a page of projects, newest first, from list: those
// numbered below before (0 for the first page), at most lim.
func pageProjects(ctx context.Context, cursor api.CursorParam, limit api.LimitParam, list func(before int64, lim int32) ([]project, error)) (api.ProjectPage, error) {
	page := api.ProjectPage{Items: []api.Project{}}
	var before int64
	if cursor != "" {
		c, err := decodeCursor(string(cursor))
		if err != nil {
			return page, err
		}
		if before, err = strconv.ParseInt(c, 10, 64); err != nil || before < 1 {
			return page, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
	}
	lim := limitOr(limit)
	js, err := list(before, int32(lim+1)) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if err != nil {
		return page, internalError(err)
	}
	if len(js) > lim {
		js = js[:lim]
		page.NextCursor = encodeCursor(strconv.FormatInt(js[lim-1].Number, 10))
	}
	if page.Items, err = projectsAPI(ctx, js); err != nil {
		return page, err
	}
	return page, nil
}

func (s *Server) ListOrgProjects(ctx context.Context, req api.ListOrgProjectsRequestObject) (api.ListOrgProjectsResponseObject, error) {
	oid, err := q(ctx).OwnerOrg(ctx, req.Org)
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	page, err := s.listProjects(ctx, oid, ownerState(string(req.Params.State)), req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListOrgProjects200JSONResponse(page), nil
}

func (s *Server) ListUserProjects(ctx context.Context, req api.ListUserProjectsRequestObject) (api.ListUserProjectsResponseObject, error) {
	if strings.HasPrefix(strings.ToLower(req.Login), "deleted-") { // as getUser
		return nil, notFound()
	}
	if _, err := q(ctx).GetProfile(ctx, req.Login); store.NotFound(err) {
		return nil, notFound()
	} else if err != nil {
		return nil, internalError(err)
	}
	oid, err := q(ctx).PersonalOrgOf(ctx, req.Login)
	if store.NotFound(err) {
		return api.ListUserProjects200JSONResponse(api.ProjectPage{Items: []api.Project{}}), nil
	}
	if err != nil {
		return nil, internalError(err)
	}
	page, err := s.listProjects(ctx, oid, ownerState(string(req.Params.State)), req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListUserProjects200JSONResponse(page), nil
}

func (s *Server) createProject(ctx context.Context, oid uuid.UUID, owner string, b api.CreateProject) (api.Project, error) {
	p := principalFrom(ctx)
	if p == nil {
		return api.Project{}, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	title := strings.TrimSpace(b.Title)
	if title == "" {
		return api.Project{}, problem(http.StatusBadRequest, "invalid_request", "The title is blank.")
	}
	// From a repo's Projects tab: linked to it, which needs what linking does.
	var link *repoRow
	if b.Repository != "" {
		var err error
		if link, err = linkableRepo(ctx, owner, b.Repository); err != nil {
			return api.Project{}, err
		}
	}
	id := uuid.New()
	err := q(ctx).CreateProject(ctx, db.CreateProjectParams{ID: id, OrgID: oid, Title: title, ShortDescription: b.ShortDescription,
		Public: b.Public, CreatorID: uuidPtr(p.ID), At: s.now()})
	switch {
	case store.IsCode(err, "42501"):
		return api.Project{}, problem(http.StatusForbidden, "forbidden", "Making a project here needs org.projects.create.")
	case store.IsCode(err, "23514"):
		return api.Project{}, problem(http.StatusBadRequest, "invalid_request", "That isn't a project Hagane can keep.")
	case err != nil:
		return api.Project{}, internalError(err)
	}
	j, err := q(ctx).GetProject(ctx, id)
	if err != nil {
		return api.Project{}, internalError(err)
	}
	out, err := oneProjectAPI(ctx, j)
	if err != nil {
		return api.Project{}, err
	}
	if link != nil {
		if _, err := s.linkRepo(ctx, j, link); err != nil {
			return api.Project{}, err
		}
		projectAudited(ctx, j, map[string]any{"repository": link.Name})
	} else {
		projectAudited(ctx, j, nil)
	}
	emitProject(ctx, j, "project.created", nil)
	if link != nil {
		emitRepoLink(ctx, j, link, "project.repo_linked")
	}
	return out, nil
}

func (s *Server) CreateOrgProject(ctx context.Context, req api.CreateOrgProjectRequestObject) (api.CreateOrgProjectResponseObject, error) {
	oid, err := q(ctx).OwnerOrg(ctx, req.Org)
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	out, err := s.createProject(ctx, oid, req.Org, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateOrgProject201JSONResponse(out), nil
}

func (s *Server) CreateUserProject(ctx context.Context, req api.CreateUserProjectRequestObject) (api.CreateUserProjectResponseObject, error) {
	oid, err := s.personalOrg(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.createProject(ctx, oid, principalFrom(ctx).Login, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateUserProject201JSONResponse(out), nil
}

// --- a project ---

func (s *Server) GetProject(ctx context.Context, _ api.GetProjectRequestObject) (api.GetProjectResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	by, err := refs(ctx, idSet{}.with(j.CreatorID).list())
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetProject200JSONResponse(projectAPI(j, by, viewerPermissions(ctx))), nil
}

func (s idSet) with(ids ...*uuid.UUID) idSet {
	s.add(ids...)
	return s
}

func (s *Server) UpdateProject(ctx context.Context, req api.UpdateProjectRequestObject) (api.UpdateProjectResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	b := *req.Body
	arg := db.UpdateProjectParams{ID: j.ID, Title: j.Title, ShortDescription: j.ShortDescription, Public: j.Public,
		ClosedAt: j.ClosedAt, BaseRole: j.BaseRole, At: s.now()}
	changes := map[string]any{}
	if b.Title != nil {
		t := strings.TrimSpace(*b.Title)
		if t == "" {
			return nil, problem(http.StatusBadRequest, "invalid_request", "The title is blank.")
		}
		if t != j.Title {
			changes["title"] = map[string]any{"from": j.Title}
			arg.Title = t
		}
	}
	if b.ShortDescription != nil && *b.ShortDescription != j.ShortDescription {
		changes["short_description"] = map[string]any{"from": j.ShortDescription}
		arg.ShortDescription = *b.ShortDescription
	}
	if b.Public != nil && *b.Public != j.Public {
		changes["public"] = map[string]any{"from": j.Public}
		arg.Public = *b.Public
	}
	if b.BaseRole != nil && string(*b.BaseRole) != j.BaseRole {
		if j.Personal {
			return nil, problem(http.StatusBadRequest, "invalid_request", "A user's project has no members to give a base role.")
		}
		changes["base_role"] = map[string]any{"from": j.BaseRole}
		arg.BaseRole = string(*b.BaseRole)
	}
	typ := "project.edited"
	if b.Closed != nil && *b.Closed != (j.ClosedAt != nil) {
		if *b.Closed {
			now := s.now()
			arg.ClosedAt, typ = &now, "project.closed"
		} else {
			arg.ClosedAt, typ = nil, "project.reopened"
		}
	}
	if len(changes) == 0 && typ == "project.edited" {
		out, err := oneProjectAPI(ctx, j)
		if err != nil {
			return nil, err
		}
		return api.UpdateProject200JSONResponse(out), nil
	}
	n, err := q(ctx).UpdateProject(ctx, arg)
	switch {
	case store.IsCode(err, "23514"):
		return nil, problem(http.StatusBadRequest, "invalid_request", "That isn't a project Hagane can keep.")
	case err != nil:
		return nil, internalError(err)
	case n == 0:
		return nil, notFound()
	}
	if j, err = q(ctx).GetProject(ctx, j.ID); store.NotFound(err) {
		// It was made private, or a role taken away, as it changed: the
		// change stands, and the caller reads it no more.
		return nil, notFound()
	} else if err != nil {
		return nil, internalError(err)
	}
	out, err := oneProjectAPI(ctx, j)
	if err != nil {
		return nil, err
	}
	changed := []string{}
	for k := range changes {
		changed = append(changed, k)
	}
	slices.Sort(changed)
	projectAudited(ctx, j, map[string]any{"changed": changed, "event": typ})
	if len(changes) > 0 {
		emitProject(ctx, j, "project.edited", map[string]any{"changes": changes})
	}
	if typ != "project.edited" {
		emitProject(ctx, j, typ, nil)
	}
	return api.UpdateProject200JSONResponse(out), nil
}

func (s *Server) DeleteProject(ctx context.Context, _ api.DeleteProjectRequestObject) (api.DeleteProjectResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DeleteProject(ctx, j.ID)
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, notFound()
	}
	projectAudited(ctx, j, nil)
	// Its events go with it (no one reads them now). A public one's
	// deletion is the org's news, as anyone could read it; a private one's
	// isn't sent, as its readers are gone with it.
	if j.Public {
		st := stateFrom(ctx)
		st.events = append(st.events, outEvent{typ: "project.deleted", perm: "org.read",
			payload: map[string]any{"project": projectRef(j), "deleted_at": s.now()},
			project: &projectEvent{org: j.OrgID, enterprise: j.EnterpriseID, gone: true}})
	}
	return api.DeleteProject204Response{}, nil
}

// --- an issue's projects ---

func (s *Server) ListIssueProjects(ctx context.Context, req api.ListIssueProjectsRequestObject) (api.ListIssueProjectsResponseObject, error) {
	sc := s.issueScope(ctx)
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	items, err := q(ctx).IssueItems(ctx, db.IssueItemsParams{IssueID: &i.ID, Lim: 100})
	if err != nil {
		return nil, internalError(err)
	}
	out := api.IssueProjectList{Items: []api.IssueProject{}}
	if len(items) == 0 {
		return api.ListIssueProjects200JSONResponse(out), nil
	}
	pids, iids := idSet{}, make([]uuid.UUID, len(items))
	for n, it := range items {
		pids.add(&it.ProjectID)
		iids[n] = it.ID
	}
	rows, err := q(ctx).ProjectsByID(ctx, pids.list())
	if err != nil {
		return nil, internalError(err)
	}
	js := make([]project, 0, len(rows))
	for _, r := range rows {
		js = append(js, project(r))
	}
	apis, err := projectsAPI(ctx, js)
	if err != nil {
		return nil, err
	}
	byID := map[uuid.UUID]api.Project{}
	for _, p := range apis {
		byID[p.Id] = p
	}
	vals, err := q(ctx).ProjectItemValues(ctx, iids)
	if err != nil {
		return nil, internalError(err)
	}
	fs, err := q(ctx).ListProjectsFields(ctx, pids.list())
	if err != nil {
		return nil, internalError(err)
	}
	fields := map[uuid.UUID][]db.ProjectField{}
	for _, f := range fs {
		fields[f.ProjectID] = append(fields[f.ProjectID], f)
	}
	for _, it := range items {
		if _, ok := byID[it.ProjectID]; !ok {
			continue
		}
		ip := api.IssueProject{Project: byID[it.ProjectID], ItemId: it.ID, Archived: it.ArchivedAt != nil, Fields: []api.ProjectItemValue{}}
		for _, v := range vals {
			if v.ItemID != it.ID {
				continue
			}
			for _, f := range fields[it.ProjectID] {
				if f.ID == v.FieldID {
					pv := itemValueAPI(f, v)
					ip.Fields = append(ip.Fields, pv)
					if strings.EqualFold(f.Name, "status") && f.Kind == string(api.ProjectFieldSingleSelect) {
						ip.Status = pv.SingleSelectOption.Name
					}
				}
			}
		}
		out.Items = append(out.Items, ip)
	}
	return api.ListIssueProjects200JSONResponse(out), nil
}

// today is the date a filter's @today and @current are of.
func (s *Server) today() time.Time {
	y, m, d := s.now().UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
