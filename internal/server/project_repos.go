package server

import (
	"context"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Projects and repos, many to many (00173, PL8): a project is linked to
// repos of its own owner, as GitHub's linkProjectV2ToRepository does, and a
// repo lists the linked projects its reader reads. Linking and unlinking
// take project.admin (the operation's) and repo.settings.write on the
// repo: the repo's Projects tab is the repo's to show, as its settings
// are, and the project's admins say where it is shown. The policies say
// both again. Adding an issue to a project never links its repo.

// linkableRepo is the owner's repo name, which the request may link: 404
// when it can't see it, 403 without repo.settings.write.
func linkableRepo(ctx context.Context, owner, name string) (*repoRow, error) {
	a, err := q(ctx).AuthorizeRepo(ctx, db.AuthorizeRepoParams{Owner: owner, Name: name})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "The owner has no repo "+name+" that you can see.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	if a.Deleted || !slices.Contains(a.Effective, "repo.metadata.read") {
		return nil, problem(http.StatusNotFound, "not_found", "The owner has no repo "+name+" that you can see.")
	}
	if !slices.Contains(a.Effective, "repo.settings.write") {
		return nil, problem(http.StatusForbidden, "forbidden", "Linking a project to "+name+" needs repo.settings.write on it.")
	}
	row, err := q(ctx).GetRepo(ctx, a.RepoID)
	if err != nil {
		return nil, internalError(err)
	}
	return fromGetRepo(row), nil
}

// linkRepo links r to j: whether it wasn't linked before.
func (s *Server) linkRepo(ctx context.Context, j project, r *repoRow) (bool, error) {
	p := principalFrom(ctx)
	n, err := q(ctx).LinkProjectRepo(ctx, db.LinkProjectRepoParams{ProjectID: j.ID, RepoID: uuid.MustParse(r.ID),
		LinkedBy: uuidPtr(p.ID), At: s.now()})
	switch {
	case store.IsConstraint(err, "project_repos_limit"):
		return false, problem(http.StatusConflict, "too_many", "A project links at most 100 repos.")
	case store.IsConstraint(err, "project_repos_owner"):
		return false, problem(http.StatusBadRequest, "other_owner", "A project links only repos of its own owner.")
	case store.IsCode(err, "42501"):
		return false, problem(http.StatusForbidden, "forbidden", "Linking needs project.admin and repo.settings.write.")
	case err != nil:
		return false, internalError(err)
	}
	return n > 0, nil
}

// emitRepoLink queues project.repo_linked or project.repo_unlinked: read
// by those who read the project and the repo both, as it names the repo.
func emitRepoLink(ctx context.Context, j project, r *repoRow, typ string) {
	rid := uuid.MustParse(r.ID)
	st := stateFrom(ctx)
	st.events = append(st.events, outEvent{typ: typ, perm: "repo.metadata.read",
		payload: map[string]any{"project": projectRef(j), "repository": map[string]any{"id": r.ID, "name": r.Name, "full_name": r.Owner + "/" + r.Name}},
		project: &projectEvent{id: j.ID, org: j.OrgID, enterprise: j.EnterpriseID, repo: &rid}})
}

func (s *Server) LinkProjectRepo(ctx context.Context, req api.LinkProjectRepoRequestObject) (api.LinkProjectRepoResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	r, err := linkableRepo(ctx, j.OwnerLogin, req.Repo)
	if err != nil {
		return nil, err
	}
	made, err := s.linkRepo(ctx, j, r)
	if err != nil {
		return nil, err
	}
	projectAudited(ctx, j, map[string]any{"repository": r.Name, "repo_id": r.ID})
	if made {
		emitRepoLink(ctx, j, r, "project.repo_linked")
	}
	return api.LinkProjectRepo200JSONResponse(s.toAPI(r)), nil
}

func (s *Server) UnlinkProjectRepo(ctx context.Context, req api.UnlinkProjectRepoRequestObject) (api.UnlinkProjectRepoResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	r, err := linkableRepo(ctx, j.OwnerLogin, req.Repo)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).UnlinkProjectRepo(ctx, db.UnlinkProjectRepoParams{ProjectID: j.ID, RepoID: uuid.MustParse(r.ID)})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "The project isn't linked to "+r.Name+".")
	}
	projectAudited(ctx, j, map[string]any{"repository": r.Name, "repo_id": r.ID})
	emitRepoLink(ctx, j, r, "project.repo_unlinked")
	return api.UnlinkProjectRepo204Response{}, nil
}

func (s *Server) ListProjectRepos(ctx context.Context, req api.ListProjectReposRequestObject) (api.ListProjectReposResponseObject, error) {
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListProjectRepos(ctx, db.ListProjectReposParams{ProjectID: projectFrom(ctx).ID, After: after, Lim: int32(limit + 1)})
	if err != nil {
		return nil, internalError(err)
	}
	page := api.RepositoryPage{Items: []api.Repository{}}
	for i, row := range rows {
		if i == limit {
			page.NextCursor = encodeCursor(page.Items[limit-1].Name)
			break
		}
		page.Items = append(page.Items, s.toAPI(fromGetRepo(db.GetRepoRow(row))))
	}
	return api.ListProjectRepos200JSONResponse(page), nil
}

func (s *Server) ListRepoProjects(ctx context.Context, req api.ListRepoProjectsRequestObject) (api.ListRepoProjectsResponseObject, error) {
	r := s.repoFrom(ctx)
	rid := uuid.MustParse(r.ID)
	state := ownerState(string(req.Params.State))
	page, err := pageProjects(ctx, req.Params.Cursor, req.Params.Limit, func(before int64, lim int32) ([]project, error) {
		rows, err := q(ctx).ListRepoProjects(ctx, db.ListRepoProjectsParams{RepoID: rid, State: state, Before: before, Lim: lim})
		js := make([]project, 0, len(rows))
		for _, x := range rows {
			js = append(js, project(x))
		}
		return js, err
	})
	if err != nil {
		return nil, err
	}
	return api.ListRepoProjects200JSONResponse(page), nil
}
