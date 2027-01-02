package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Stars: a user's mark on a repo they can see. Anyone who can see the repo
// sees how many have starred it, and who.

func repoStar(ctx context.Context, repo uuid.UUID) (api.RepoStar, error) {
	r, err := q(ctx).RepoStar(ctx, repo)
	if err != nil {
		return api.RepoStar{}, internalError(err)
	}
	return api.RepoStar{Starred: r.Starred, Count: r.Count}, nil
}

func (s *Server) GetRepoStar(ctx context.Context, _ api.GetRepoStarRequestObject) (api.GetRepoStarResponseObject, error) {
	st, err := repoStar(ctx, uuid.MustParse(s.repoFrom(ctx).ID))
	if err != nil {
		return nil, err
	}
	return api.GetRepoStar200JSONResponse(st), nil
}

// stargazer is the caller, when they may star: users only.
func stargazer(ctx context.Context) error {
	p := principalFrom(ctx)
	if p == nil {
		return problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	if p.Kind != "user" {
		return problem(http.StatusForbidden, "forbidden", "Only users star repositories.")
	}
	return nil
}

func (s *Server) StarRepo(ctx context.Context, _ api.StarRepoRequestObject) (api.StarRepoResponseObject, error) {
	if err := stargazer(ctx); err != nil {
		return nil, err
	}
	rid := uuid.MustParse(s.repoFrom(ctx).ID)
	if err := q(ctx).StarRepo(ctx, db.StarRepoParams{RepoID: rid, At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	st, err := repoStar(ctx, rid)
	if err != nil {
		return nil, err
	}
	stateFrom(ctx).resource = "repo:" + rid.String()
	return api.StarRepo200JSONResponse(st), nil
}

func (s *Server) UnstarRepo(ctx context.Context, _ api.UnstarRepoRequestObject) (api.UnstarRepoResponseObject, error) {
	if err := stargazer(ctx); err != nil {
		return nil, err
	}
	rid := uuid.MustParse(s.repoFrom(ctx).ID)
	if err := q(ctx).UnstarRepo(ctx, rid); err != nil {
		return nil, internalError(err)
	}
	st, err := repoStar(ctx, rid)
	if err != nil {
		return nil, err
	}
	stateFrom(ctx).resource = "repo:" + rid.String()
	return api.UnstarRepo200JSONResponse(st), nil
}

// starCursor is a page's last star: when, and whose (or of which repo).
func starCursor(at time.Time, id uuid.UUID) string {
	return encodeCursor(at.UTC().Format(time.RFC3339Nano) + "|" + id.String())
}

func parseStarCursor(c string) (*time.Time, *uuid.UUID, error) {
	raw, err := cursorOr(c)
	if err != nil || raw == "" {
		return nil, nil, err
	}
	a, b, ok := strings.Cut(raw, "|")
	at, terr := time.Parse(time.RFC3339Nano, a)
	id, ierr := uuid.Parse(b)
	if !ok || terr != nil || ierr != nil {
		return nil, nil, invalid("cursor", "not a cursor this list gave")
	}
	return &at, &id, nil
}

func (s *Server) ListStargazers(ctx context.Context, req api.ListStargazersRequestObject) (api.ListStargazersResponseObject, error) {
	at, id, err := parseStarCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).RepoStargazers(ctx, db.RepoStargazersParams{RepoID: uuid.MustParse(s.repoFrom(ctx).ID), AfterAt: at, AfterID: id,
		Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.PrincipalID)
	}
	who, err := refs(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.StargazerPage{Items: []api.Stargazer{}}
	for i, r := range rows {
		if i == limit {
			last := rows[limit-1]
			page.NextCursor = starCursor(last.At, last.PrincipalID)
			break
		}
		ref, ok := who[r.PrincipalID]
		if !ok {
			ref = ghost
		}
		page.Items = append(page.Items, api.Stargazer{User: ref, StarredAt: r.At})
	}
	return api.ListStargazers200JSONResponse(page), nil
}

func (s *Server) ListStarredRepos(ctx context.Context, req api.ListStarredReposRequestObject) (api.ListStarredReposResponseObject, error) {
	if p := principalFrom(ctx); p == nil {
		return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	at, id, err := parseStarCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).MyStarredRepos(ctx, db.MyStarredReposParams{AfterAt: at, AfterID: id, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.RepositoryPage{Items: []api.Repository{}}
	for i, r := range rows {
		if i == limit {
			last := rows[limit-1]
			page.NextCursor = starCursor(last.StarredAt, last.ID)
			break
		}
		page.Items = append(page.Items, s.toAPI(fromGetRepo(db.GetRepoRow{ID: r.ID, EnterpriseID: r.EnterpriseID, OrgID: r.OrgID, Name: r.Name, Description: r.Description, Visibility: r.Visibility, DefaultBranch: r.DefaultBranch, ObjectFormat: r.ObjectFormat, Archived: r.Archived, Version: r.Version, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, DeletedAt: r.DeletedAt, GitdbID: r.GitdbID, DeletedWithOrg: r.DeletedWithOrg, Properties: r.Properties, Topics: r.Topics, ForkOf: r.ForkOf, ForkRoot: r.ForkRoot, Importing: r.Importing, ImportGeneration: r.ImportGeneration, IsTemplate: r.IsTemplate, OwnerLogin: r.OwnerLogin, GitdbOrg: r.GitdbOrg, OwnerUser: r.OwnerUser})))
	}
	return api.ListStarredRepos200JSONResponse(page), nil
}
