package server

// Personal repositories: a user's own, in their personal org (00074), a
// hidden org row named after them that only they are a member of.

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

const createUserRepoOp = "createUserRepository"

func (s *Server) CreateUserRepository(ctx context.Context, req api.CreateUserRepositoryRequestObject) (api.CreateUserRepositoryResponseObject, error) {
	r, err := s.createRepo(ctx, createUserRepoOp, string(req.Params.IdempotencyKey), *req.Body, func() (uuid.UUID, error) {
		return s.personalOrg(ctx)
	})
	if err != nil {
		return nil, err
	}
	return api.CreateUserRepository201JSONResponse{Body: s.toAPI(r), Headers: api.CreateUserRepository201ResponseHeaders{ETag: etag(r)}}, nil
}

// personalOrg is the caller's personal org, made the first time.
func (s *Server) personalOrg(ctx context.Context) (uuid.UUID, error) {
	id, err := q(ctx).PersonalOrg(ctx, s.now())
	switch {
	case store.IsCode(err, "42501"):
		return uuid.Nil, problem(http.StatusForbidden, "forbidden", "Only users have personal repositories.")
	case err != nil:
		return uuid.Nil, internalError(err)
	}
	return id, nil
}

// ListUserRepositories lists a user's personal repos, as
// ListOrgRepositories does an org's.
func (s *Server) ListUserRepositories(ctx context.Context, req api.ListUserRepositoriesRequestObject) (api.ListUserRepositoriesResponseObject, error) {
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(strings.ToLower(req.Login), "deleted-") { // as getUser
		return nil, notFound()
	}
	if _, err := q(ctx).GetProfile(ctx, req.Login); store.NotFound(err) {
		return nil, notFound()
	} else if err != nil {
		return nil, internalError(err)
	}
	page := api.RepositoryPage{Items: []api.Repository{}}
	org, err := q(ctx).PersonalOrgOf(ctx, req.Login)
	if store.NotFound(err) {
		return api.ListUserRepositories200JSONResponse(page), nil
	}
	if err != nil {
		return nil, internalError(err)
	}
	need, deleted := "repo.metadata.read", req.Params.State == api.ListUserRepositoriesParamsStateDeleted
	if deleted {
		need = "repo.restore"
	}
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListOrgRepos(ctx, db.ListOrgReposParams{OrgID: org, Deleted: deleted, After: after, Need: need, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	for i, row := range rows {
		if i == limit {
			page.NextCursor = encodeCursor(page.Items[limit-1].Name)
			break
		}
		page.Items = append(page.Items, s.toAPI(fromGetRepo(db.GetRepoRow(row))))
	}
	return api.ListUserRepositories200JSONResponse(page), nil
}
