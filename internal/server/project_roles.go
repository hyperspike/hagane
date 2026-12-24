package server

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A project's workflows, and who has a role on it.

func optionName(f *db.ProjectField, id *uuid.UUID) string {
	if f == nil || id == nil {
		return ""
	}
	for _, o := range projectOptions(*f) {
		if o.ID == *id {
			return o.Name
		}
	}
	return ""
}

func (s *Server) workflowsAPI(ctx context.Context, j project, ws []db.ProjectWorkflow) ([]api.ProjectWorkflow, error) {
	fields, err := q(ctx).ListProjectFields(ctx, j.ID)
	if err != nil {
		return nil, internalError(err)
	}
	repos := idSet{}
	for _, w := range ws {
		repos.add(w.RepoID)
	}
	names := map[uuid.UUID]string{}
	if len(repos) > 0 {
		rows, err := q(ctx).RepoNamesByID(ctx, repos.list())
		if err != nil {
			return nil, internalError(err)
		}
		for _, r := range rows {
			names[r.ID] = r.OwnerLogin + "/" + r.Name
		}
	}
	// What auto_add passed over for want of room is its admins'.
	admin := slices.Contains(viewerPermissions(ctx), "project.admin")
	out := make([]api.ProjectWorkflow, 0, len(ws))
	for _, w := range ws {
		var f *db.ProjectField
		for i := range fields {
			if w.FieldID != nil && fields[i].ID == *w.FieldID {
				f = &fields[i]
			}
		}
		a := api.ProjectWorkflow{Kind: api.ProjectWorkflowKind(w.Kind), Enabled: w.Enabled, Filter: w.Filter, Values: []string{},
			Value: optionName(f, w.OptionID)}
		if f != nil {
			a.FieldId = f.ID
		}
		for _, o := range w.OptionIds {
			if n := optionName(f, &o); n != "" {
				a.Values = append(a.Values, n)
			}
		}
		if w.RepoID != nil {
			// A repo the reader can't see isn't named.
			a.Repository = names[*w.RepoID]
		}
		if admin {
			a.Skipped = int(w.Skipped)
			if w.SkippedAt != nil {
				a.SkippedAt = *w.SkippedAt
			}
		}
		out = append(out, a)
	}
	return out, nil
}

func (s *Server) ListProjectWorkflows(ctx context.Context, _ api.ListProjectWorkflowsRequestObject) (api.ListProjectWorkflowsResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	ws, err := q(ctx).ListProjectWorkflows(ctx, j.ID)
	if err != nil {
		return nil, internalError(err)
	}
	out, err := s.workflowsAPI(ctx, j, ws)
	if err != nil {
		return nil, err
	}
	return api.ListProjectWorkflows200JSONResponse(api.ProjectWorkflowList{Items: out}), nil
}

func selectOption(f db.ProjectField, v string) (uuid.UUID, error) {
	id, idErr := uuid.Parse(strings.TrimSpace(v))
	for _, o := range projectOptions(f) {
		if (idErr == nil && o.ID == id) || strings.EqualFold(o.Name, strings.TrimSpace(v)) {
			return o.ID, nil
		}
	}
	return uuid.Nil, problem(http.StatusBadRequest, "unknown_option", "The field "+f.Name+" has no option "+v+".")
}

func (s *Server) UpdateProjectWorkflow(ctx context.Context, req api.UpdateProjectWorkflowRequestObject) (api.UpdateProjectWorkflowResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	w, err := q(ctx).GetProjectWorkflow(ctx, db.GetProjectWorkflowParams{ProjectID: j.ID, Kind: string(req.Workflow)})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	fields, err := q(ctx).ListProjectFields(ctx, j.ID)
	if err != nil {
		return nil, internalError(err)
	}
	b := *req.Body
	kind := w.Kind
	sets := kind != "auto_add" && kind != "auto_archive"
	if !sets && (b.Field != nil || b.Value != nil || b.Values != nil) {
		return nil, problem(http.StatusBadRequest, "invalid_request", kind+" sets no field.")
	}
	if sets && (b.Repository != nil || b.Filter != nil) {
		return nil, problem(http.StatusBadRequest, "invalid_request", kind+" has no repository or filter.")
	}
	if kind != "auto_add" && b.Repository != nil {
		return nil, problem(http.StatusBadRequest, "invalid_request", "Only auto_add has a repository.")
	}
	if (kind == "status_closes" && b.Value != nil) || (kind != "status_closes" && b.Values != nil) {
		return nil, problem(http.StatusBadRequest, "invalid_request", "status_closes takes values; the others a value.")
	}
	var field *db.ProjectField
	if w.FieldID != nil {
		for i := range fields {
			if fields[i].ID == *w.FieldID {
				field = &fields[i]
			}
		}
	}
	if b.Field != nil {
		f, ok := (&filterContext{fields: fields}).field(strings.TrimSpace(*b.Field))
		if !ok || f.Kind != string(api.ProjectFieldSingleSelect) {
			return nil, problem(http.StatusBadRequest, "unknown_field", "A workflow sets a single_select field of the project's.")
		}
		if field == nil || field.ID != f.ID {
			w.OptionID, w.OptionIds = nil, []uuid.UUID{}
		}
		field, w.FieldID = &f, &f.ID
	}
	if b.Value != nil {
		if field == nil {
			return nil, problem(http.StatusBadRequest, "unknown_field", "Say which field the workflow sets.")
		}
		o, err := selectOption(*field, *b.Value)
		if err != nil {
			return nil, err
		}
		w.OptionID = &o
	}
	if b.Values != nil {
		if field == nil {
			return nil, problem(http.StatusBadRequest, "unknown_field", "Say which field the workflow watches.")
		}
		w.OptionIds = []uuid.UUID{}
		for _, v := range *b.Values {
			o, err := selectOption(*field, v)
			if err != nil {
				return nil, err
			}
			w.OptionIds = append(w.OptionIds, o)
		}
	}
	if b.Repository != nil {
		w.RepoID = nil
		if r := strings.TrimSpace(*b.Repository); r != "" {
			owner, name, _ := strings.Cut(r, "/")
			row, err := q(ctx).RepoByName(ctx, db.RepoByNameParams{Owner: owner, Name: name})
			if store.NotFound(err) || (err == nil && row.OrgID != j.OrgID) {
				return nil, problem(http.StatusBadRequest, "unknown_repository", "auto_add watches a repository of the project's owner that you can read.")
			}
			if err != nil {
				return nil, internalError(err)
			}
			w.RepoID = &row.ID
		}
	}
	if b.Filter != nil {
		mode := archiveFilter
		if kind == "auto_add" {
			mode = addFilter
		}
		fc := &filterContext{ctx: ctx, j: j, fields: fields, mode: mode, today: s.today()}
		ts, err := fc.parse(*b.Filter)
		if err != nil {
			return nil, err
		}
		w.Filter, w.Terms = strings.TrimSpace(*b.Filter), termsJSON(ts)
	}
	if b.Enabled != nil {
		w.Enabled = *b.Enabled
	}
	if w.Enabled {
		switch {
		case kind == "auto_add" && w.RepoID == nil:
			return nil, problem(http.StatusBadRequest, "invalid_request", "auto_add needs a repository.")
		case kind == "auto_archive" && strings.TrimSpace(w.Filter) == "":
			return nil, problem(http.StatusBadRequest, "invalid_request", "auto_archive needs a filter: it would archive everything.")
		case sets && kind != "status_closes" && (w.FieldID == nil || w.OptionID == nil):
			return nil, problem(http.StatusBadRequest, "invalid_request", kind+" needs a field and the option it sets.")
		case kind == "status_closes" && (w.FieldID == nil || len(w.OptionIds) == 0):
			return nil, problem(http.StatusBadRequest, "invalid_request", "status_closes needs a field and the options that close.")
		}
	}
	if w.OptionIds == nil {
		w.OptionIds = []uuid.UUID{}
	}
	if len(w.Terms) == 0 {
		w.Terms = []byte("[]")
	}
	out, err := q(ctx).UpdateProjectWorkflow(ctx, db.UpdateProjectWorkflowParams{ProjectID: j.ID, Kind: kind, Enabled: w.Enabled,
		FieldID: w.FieldID, OptionID: w.OptionID, OptionIds: w.OptionIds, RepoID: w.RepoID, Filter: w.Filter, Terms: w.Terms, At: s.now()})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	apis, err := s.workflowsAPI(ctx, j, []db.ProjectWorkflow{out})
	if err != nil {
		return nil, err
	}
	projectAudited(ctx, j, map[string]any{"workflow": kind, "enabled": out.Enabled})
	return api.UpdateProjectWorkflow200JSONResponse(apis[0]), nil
}

// --- roles ---

func (s *Server) ListProjectCollaborators(ctx context.Context, _ api.ListProjectCollaboratorsRequestObject) (api.ListProjectCollaboratorsResponseObject, error) {
	pr := projectFrom(ctx)
	cs, err := q(ctx).ListProjectCollaborators(ctx, pr.ID)
	if err != nil {
		return nil, internalError(err)
	}
	ts, err := q(ctx).ListProjectTeams(ctx, pr.ID)
	if err != nil {
		return nil, internalError(err)
	}
	who := idSet{}
	for _, c := range cs {
		who.add(&c.PrincipalID)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := api.ProjectCollaboratorList{Items: []api.ProjectCollaborator{}}
	for _, c := range cs {
		out.Items = append(out.Items, api.ProjectCollaborator{User: refOf(by, &c.PrincipalID), Role: api.ProjectRole(c.Role)})
	}
	for _, t := range ts {
		out.Items = append(out.Items, api.ProjectCollaborator{Team: t.Slug, Role: api.ProjectRole(t.Role)})
	}
	return api.ListProjectCollaborators200JSONResponse(out), nil
}

func (s *Server) SetProjectCollaborator(ctx context.Context, req api.SetProjectCollaboratorRequestObject) (api.SetProjectCollaboratorResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	pid, err := q(ctx).PrincipalOfEnterprise(ctx, db.PrincipalOfEnterpriseParams{Login: req.Login, EnterpriseID: j.EnterpriseID})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "No one of the project's enterprise is "+req.Login+".")
	}
	if err != nil {
		return nil, internalError(err)
	}
	err = q(ctx).SetProjectCollaborator(ctx, db.SetProjectCollaboratorParams{ProjectID: j.ID, PrincipalID: pid, Role: string(req.Body.Role), At: s.now()})
	if store.IsCode(err, "23503") {
		return nil, problem(http.StatusNotFound, "not_found", "No one of the project's enterprise is "+req.Login+".")
	}
	if err != nil {
		return nil, internalError(err)
	}
	by, err := refs(ctx, []uuid.UUID{pid})
	if err != nil {
		return nil, internalError(err)
	}
	projectAudited(ctx, j, map[string]any{"collaborator": req.Login, "role": req.Body.Role})
	return api.SetProjectCollaborator200JSONResponse(api.ProjectCollaborator{User: refOf(by, &pid), Role: req.Body.Role}), nil
}

func (s *Server) RemoveProjectCollaborator(ctx context.Context, req api.RemoveProjectCollaboratorRequestObject) (api.RemoveProjectCollaboratorResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	pid, err := q(ctx).PrincipalOfEnterprise(ctx, db.PrincipalOfEnterpriseParams{Login: req.Login, EnterpriseID: j.EnterpriseID})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	n, err := q(ctx).RemoveProjectCollaborator(ctx, db.RemoveProjectCollaboratorParams{ProjectID: j.ID, PrincipalID: pid})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, notFound()
	}
	projectAudited(ctx, j, map[string]any{"collaborator": req.Login})
	return api.RemoveProjectCollaborator204Response{}, nil
}

func (s *Server) projectTeam(ctx context.Context, j project, slug string) (uuid.UUID, error) {
	if j.Personal {
		return uuid.Nil, problem(http.StatusNotFound, "not_found", "A user's project has no teams.")
	}
	id, err := q(ctx).TeamOfOrg(ctx, db.TeamOfOrgParams{OrgID: j.OrgID, Slug: slug})
	if store.NotFound(err) {
		return uuid.Nil, problem(http.StatusNotFound, "not_found", "The project's org has no team "+slug+".")
	}
	if err != nil {
		return uuid.Nil, internalError(err)
	}
	return id, nil
}

func (s *Server) SetProjectTeam(ctx context.Context, req api.SetProjectTeamRequestObject) (api.SetProjectTeamResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	tid, err := s.projectTeam(ctx, j, req.Team)
	if err != nil {
		return nil, err
	}
	err = q(ctx).SetProjectTeam(ctx, db.SetProjectTeamParams{ProjectID: j.ID, TeamID: tid, Role: string(req.Body.Role), At: s.now()})
	if store.IsCode(err, "23503") {
		return nil, problem(http.StatusNotFound, "not_found", "The project's org has no team "+req.Team+".")
	}
	if err != nil {
		return nil, internalError(err)
	}
	projectAudited(ctx, j, map[string]any{"team": req.Team, "role": req.Body.Role})
	return api.SetProjectTeam200JSONResponse(api.ProjectCollaborator{Team: req.Team, Role: req.Body.Role}), nil
}

func (s *Server) RemoveProjectTeam(ctx context.Context, req api.RemoveProjectTeamRequestObject) (api.RemoveProjectTeamResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	tid, err := s.projectTeam(ctx, j, req.Team)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).RemoveProjectTeam(ctx, db.RemoveProjectTeamParams{ProjectID: j.ID, TeamID: tid})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, notFound()
	}
	projectAudited(ctx, j, map[string]any{"team": req.Team})
	return api.RemoveProjectTeam204Response{}, nil
}
