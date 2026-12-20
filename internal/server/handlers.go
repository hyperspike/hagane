package server

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

var _ api.StrictServerInterface = (*Server)(nil)

// repoRow is a repo as the handlers use it.
type repoRow struct {
	ID, Enterprise, OrgID, Owner, Name, Description string
	Visibility, DefaultBranch, ObjectFormat         string
	Archived                                        bool
	Version                                         int64
	Created, Updated, DeletedAt                     time.Time
}

func fromRepo(r db.Repo, owner string) *repoRow {
	out := &repoRow{
		ID: r.ID.String(), Enterprise: r.EnterpriseID.String(), OrgID: r.OrgID.String(), Owner: owner,
		Name: r.Name, Description: r.Description, Visibility: r.Visibility, DefaultBranch: r.DefaultBranch,
		ObjectFormat: r.ObjectFormat, Archived: r.Archived, Version: r.Version, Created: r.CreatedAt, Updated: r.UpdatedAt,
	}
	if r.DeletedAt != nil {
		out.DeletedAt = *r.DeletedAt
	}
	return out
}

func fromGetRepo(r db.GetRepoRow) *repoRow {
	return fromRepo(db.Repo{ID: r.ID, EnterpriseID: r.EnterpriseID, OrgID: r.OrgID, Name: r.Name, Description: r.Description,
		Visibility: r.Visibility, DefaultBranch: r.DefaultBranch, ObjectFormat: r.ObjectFormat, Archived: r.Archived,
		Version: r.Version, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, DeletedAt: r.DeletedAt}, r.OwnerLogin)
}

func (s *Server) repoFrom(ctx context.Context) *repoRow {
	r, _ := ctx.Value(repoKey).(*repoRow)
	return r
}

func (s *Server) toAPI(r *repoRow) api.Repository {
	return api.Repository{
		Id:            uuid.MustParse(r.ID),
		EnterpriseId:  uuid.MustParse(r.Enterprise),
		Owner:         api.OwnerRef{Id: uuid.MustParse(r.OrgID), Login: r.Owner, Kind: api.OwnerRefKind("org")},
		Name:          r.Name,
		FullName:      r.Owner + "/" + r.Name,
		Description:   r.Description,
		Visibility:    api.Visibility(r.Visibility),
		DefaultBranch: r.DefaultBranch,
		ObjectFormat:  api.RepositoryObjectFormat(r.ObjectFormat),
		Archived:      r.Archived,
		DeletedAt:     r.DeletedAt,
		CreatedAt:     r.Created,
		UpdatedAt:     r.Updated,
	}
}

func etag(r *repoRow) string { return fmt.Sprintf(`"v%d"`, r.Version) }

// Cursors are opaque to clients; here, the last item's sort key.
func encodeCursor(key string) string { return base64.RawURLEncoding.EncodeToString([]byte(key)) }

func decodeCursor(c string) (string, error) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return "", problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
	}
	return string(b), nil
}

func cursorOr(c string) (string, error) {
	if c == "" {
		return "", nil
	}
	return decodeCursor(c)
}

// limitOr is only a guard: the validator fills in the spec's default (30).
func limitOr(l api.LimitParam) int {
	if l == 0 {
		panic("limit default not applied by the validator")
	}
	return int(l)
}

// --- repositories ---

func (s *Server) GetRepository(ctx context.Context, _ api.GetRepositoryRequestObject) (api.GetRepositoryResponseObject, error) {
	r := s.repoFrom(ctx)
	return api.GetRepository200JSONResponse{Body: s.toAPI(r), Headers: api.GetRepository200ResponseHeaders{ETag: etag(r)}}, nil
}

func (s *Server) GetRepositoryById(ctx context.Context, _ api.GetRepositoryByIdRequestObject) (api.GetRepositoryByIdResponseObject, error) {
	r := s.repoFrom(ctx)
	return api.GetRepositoryById200JSONResponse{Body: s.toAPI(r), Headers: api.GetRepositoryById200ResponseHeaders{ETag: etag(r)}}, nil
}

// ListOrgRepositories filters by visibility and permission in the query
// (RLS and the permission function), so a page is never short.
func (s *Server) ListOrgRepositories(ctx context.Context, req api.ListOrgRepositoriesRequestObject) (api.ListOrgRepositoriesResponseObject, error) {
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	org, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	wantDeleted := req.Params.State == "deleted"
	need := "repo.metadata.read"
	if wantDeleted {
		need = "repo.restore"
	}
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListOrgRepos(ctx, db.ListOrgReposParams{OrgID: org.OrgID, Deleted: wantDeleted, After: after,
		Need: need, Lim: int32(limit + 1)})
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
	return api.ListOrgRepositories200JSONResponse(page), nil
}

const createRepoOp = "createOrgRepository"

func (s *Server) CreateOrgRepository(ctx context.Context, req api.CreateOrgRepositoryRequestObject) (api.CreateOrgRepositoryResponseObject, error) {
	p := principalFrom(ctx)
	reply := func(r *repoRow) api.CreateOrgRepositoryResponseObject {
		return api.CreateOrgRepository201JSONResponse{Body: s.toAPI(r), Headers: api.CreateOrgRepository201ResponseHeaders{ETag: etag(r)}}
	}
	key := string(req.Params.IdempotencyKey)
	if key != "" {
		id, err := q(ctx).GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{PrincipalID: uuid.MustParse(p.ID), Key: key, Operation: createRepoOp})
		switch {
		case err == nil:
			row, err := q(ctx).GetRepo(ctx, id)
			if err != nil {
				return nil, internalError(err)
			}
			stateFrom(ctx).replayed = true
			return reply(fromGetRepo(row)), nil
		case !store.NotFound(err):
			return nil, internalError(err)
		}
	}
	org, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	b := req.Body
	// Spec defaults (visibility, default_branch, object_format) are filled in
	// by the request validator before the body reaches the handler.
	id := uuid.New()
	err = q(ctx).CreateRepo(ctx, db.CreateRepoParams{
		ID: id, OrgID: org.OrgID, Name: b.Name, Description: b.Description, Visibility: string(b.Visibility),
		DefaultBranch: b.DefaultBranch, ObjectFormat: string(b.ObjectFormat), Now: s.now(),
	})
	if store.IsUniqueViolation(err, "repos_live_name") {
		return nil, problem(http.StatusConflict, "name_taken", "A repository with that name exists.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	row, err := q(ctx).GetRepo(ctx, id)
	if err != nil {
		return nil, internalError(err)
	}
	created := fromGetRepo(row)
	if key != "" {
		if err := q(ctx).PutIdempotencyKey(ctx, db.PutIdempotencyKeyParams{PrincipalID: uuid.MustParse(p.ID), Key: key,
			Operation: createRepoOp, ResourceID: id}); err != nil {
			return nil, internalError(err)
		}
	}
	// gitdb last, so a refusal above leaves nothing behind there. If the
	// commit fails after this, gitdb holds a repo with no row: a reconciler
	// sweep will remove those (not built yet).
	if err := s.git.CreateRepo(ctx, created.ID, created.ObjectFormat, created.DefaultBranch, b.AutoInit); err != nil {
		return nil, gitError(err)
	}
	stateFrom(ctx).resource = "repo:" + created.ID
	return reply(created), nil
}

func (s *Server) UpdateRepository(ctx context.Context, req api.UpdateRepositoryRequestObject) (api.UpdateRepositoryResponseObject, error) {
	if req.Params.IfMatch == "" {
		return nil, problem(http.StatusPreconditionRequired, "if_match_required", "Send If-Match with the ETag from a read.")
	}
	r := s.repoFrom(ctx)
	if string(req.Params.IfMatch) != etag(r) {
		return nil, problem(http.StatusPreconditionFailed, "stale", "The repository changed since you read it.")
	}
	b := req.Body
	if b.DefaultBranch != nil {
		if _, ok, err := s.git.Branch(ctx, r.ID, *b.DefaultBranch); err != nil {
			return nil, gitError(err)
		} else if !ok {
			return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "default_branch must exist.",
				Errors: []FieldError{{Field: "default_branch", Message: "no such branch"}}}
		}
	}
	arg := db.UpdateRepoParams{ID: uuid.MustParse(r.ID), Version: r.Version, Now: s.now(),
		Name: b.Name, Description: b.Description, DefaultBranch: b.DefaultBranch, Archived: b.Archived}
	if b.Visibility != nil {
		v := string(*b.Visibility)
		arg.Visibility = &v
	}
	updated, err := q(ctx).UpdateRepo(ctx, arg)
	switch {
	case store.NotFound(err):
		return nil, problem(http.StatusPreconditionFailed, "stale", "The repository changed since you read it.")
	case store.IsUniqueViolation(err, "repos_live_name"):
		return nil, problem(http.StatusConflict, "name_taken", "A repository with that name exists.")
	case err != nil:
		return nil, internalError(err)
	}
	if b.DefaultBranch != nil && *b.DefaultBranch != r.DefaultBranch {
		if err := s.git.SetHead(ctx, r.ID, *b.DefaultBranch); err != nil {
			return nil, gitError(err)
		}
	}
	out := fromRepo(updated, r.Owner)
	return api.UpdateRepository200JSONResponse{Body: s.toAPI(out), Headers: api.UpdateRepository200ResponseHeaders{ETag: etag(out)}}, nil
}

func (s *Server) DeleteRepository(ctx context.Context, _ api.DeleteRepositoryRequestObject) (api.DeleteRepositoryResponseObject, error) {
	r := s.repoFrom(ctx)
	if err := q(ctx).SoftDeleteRepo(ctx, db.SoftDeleteRepoParams{ID: uuid.MustParse(r.ID), Now: s.now()}); err != nil {
		return nil, internalError(err)
	}
	return api.DeleteRepository204Response{}, nil
}

func (s *Server) RestoreRepository(ctx context.Context, _ api.RestoreRepositoryRequestObject) (api.RestoreRepositoryResponseObject, error) {
	r := s.repoFrom(ctx)
	if r.DeletedAt.IsZero() {
		return nil, problem(http.StatusConflict, "not_deleted", "The repository is not deleted.")
	}
	restored, err := q(ctx).RestoreRepo(ctx, db.RestoreRepoParams{ID: uuid.MustParse(r.ID), Now: s.now()})
	switch {
	case store.IsUniqueViolation(err, "repos_live_name"):
		return nil, problem(http.StatusConflict, "name_taken", "Another repository now has this name.")
	case store.NotFound(err):
		return nil, problem(http.StatusConflict, "not_deleted", "The repository is not deleted.")
	case err != nil:
		return nil, internalError(err)
	}
	return api.RestoreRepository200JSONResponse(s.toAPI(fromRepo(restored, r.Owner))), nil
}

// --- branches ---

// refName approximates git check-ref-format for a branch name; gitdb
// re-checks. Names are always passed to git as data, never as options.
var refName = regexp.MustCompile(`^[^\x00-\x20\x7f~^:?*\[\\]+$`)

func validBranch(n string) bool {
	return refName.MatchString(n) && !strings.HasPrefix(n, "-") && !strings.HasPrefix(n, "/") &&
		!strings.HasSuffix(n, "/") && !strings.HasSuffix(n, ".lock") && !strings.HasSuffix(n, ".") &&
		!strings.Contains(n, "..") && !strings.Contains(n, "//") && !strings.Contains(n, "@{") && n != "@"
}

// gitError maps a gitdb error onto a problem: a lost compare-and-set is a
// 409, anything already a problem passes through.
func gitError(err error) error {
	var p *Problem
	if errors.As(err, &p) {
		return p
	}
	if errors.Is(err, ErrRefConflict) {
		return problem(http.StatusConflict, "ref_moved", "The branch changed meanwhile; read it again and retry.")
	}
	return internalError(err)
}

func (s *Server) ListBranches(ctx context.Context, req api.ListBranchesRequestObject) (api.ListBranchesResponseObject, error) {
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	r := s.repoFrom(ctx)
	limit := limitOr(req.Params.Limit)
	page := api.BranchPage{Items: []api.Branch{}}
	if req.Params.State == "deleted" {
		rows, err := q(ctx).ListDeletedBranches(ctx, db.ListDeletedBranchesParams{RepoID: uuid.MustParse(r.ID), After: after, Lim: int32(limit + 1)})
		if err != nil {
			return nil, internalError(err)
		}
		for i, b := range rows {
			if i == limit {
				page.NextCursor = encodeCursor(page.Items[limit-1].Name)
				break
			}
			page.Items = append(page.Items, api.Branch{Name: b.Name, Commit: b.CommitID, DeletedAt: b.DeletedAt})
		}
		return api.ListBranches200JSONResponse(page), nil
	}
	refs, more, err := s.git.ListBranches(ctx, r.ID, after, limit)
	if err != nil {
		return nil, gitError(err)
	}
	for _, b := range refs {
		page.Items = append(page.Items, api.Branch{Name: b.Name, Commit: b.Commit, Protected: b.Name == r.DefaultBranch})
	}
	if more && len(refs) > 0 {
		page.NextCursor = encodeCursor(refs[len(refs)-1].Name)
	}
	return api.ListBranches200JSONResponse(page), nil
}

func (s *Server) GetBranch(ctx context.Context, req api.GetBranchRequestObject) (api.GetBranchResponseObject, error) {
	r := s.repoFrom(ctx)
	c, ok, err := s.git.Branch(ctx, r.ID, req.Branch)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return nil, notFound()
	}
	return api.GetBranch200JSONResponse{Name: req.Branch, Commit: c, Protected: req.Branch == r.DefaultBranch}, nil
}

func (s *Server) CreateBranch(ctx context.Context, req api.CreateBranchRequestObject) (api.CreateBranchResponseObject, error) {
	b := req.Body
	if !validBranch(b.Name) {
		return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "Invalid branch name.",
			Errors: []FieldError{{Field: "name", Message: "not a valid git branch name"}}}
	}
	r := s.repoFrom(ctx)
	commit, ok, err := s.git.Branch(ctx, r.ID, b.From)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		if !commitID.MatchString(b.From) {
			return nil, problem(http.StatusBadRequest, "no_such_ref", "from must be a branch or a full commit id.")
		}
		commit = b.From
	}
	// Old "" means the branch must not exist: gitdb's CAS refuses otherwise.
	err = s.git.UpdateRefs(ctx, r.ID, RefUpdate{Name: b.Name, New: commit})
	if errors.Is(err, ErrRefConflict) {
		return nil, problem(http.StatusConflict, "exists", "The branch exists.")
	}
	if err != nil {
		return nil, gitError(err)
	}
	if err := q(ctx).DropDeletedBranch(ctx, db.DropDeletedBranchParams{RepoID: uuid.MustParse(r.ID), Name: b.Name}); err != nil {
		return nil, internalError(err)
	}
	return api.CreateBranch201JSONResponse{Name: b.Name, Commit: commit}, nil
}

func (s *Server) DeleteBranch(ctx context.Context, req api.DeleteBranchRequestObject) (api.DeleteBranchResponseObject, error) {
	r := s.repoFrom(ctx)
	c, ok, err := s.git.Branch(ctx, r.ID, req.Branch)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return nil, notFound()
	}
	if req.Branch == r.DefaultBranch {
		return nil, problem(http.StatusConflict, "default_branch", "The default branch can't be deleted.")
	}
	// The tombstone first: if gitdb refuses, the transaction rolls it back.
	if err := q(ctx).PutDeletedBranch(ctx, db.PutDeletedBranchParams{RepoID: uuid.MustParse(r.ID), Name: req.Branch,
		CommitID: c, DeletedAt: s.now()}); err != nil {
		return nil, internalError(err)
	}
	if err := s.git.UpdateRefs(ctx, r.ID, RefUpdate{Name: req.Branch, Old: c}); err != nil {
		return nil, gitError(err)
	}
	return api.DeleteBranch204Response{}, nil
}

func (s *Server) RestoreBranch(ctx context.Context, req api.RestoreBranchRequestObject) (api.RestoreBranchResponseObject, error) {
	r := s.repoFrom(ctx)
	t, err := q(ctx).GetDeletedBranch(ctx, db.GetDeletedBranchParams{RepoID: uuid.MustParse(r.ID), Name: req.Branch})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	err = s.git.UpdateRefs(ctx, r.ID, RefUpdate{Name: req.Branch, New: t.CommitID})
	if errors.Is(err, ErrRefConflict) {
		return nil, problem(http.StatusConflict, "exists", "A branch with this name exists.")
	}
	if err != nil {
		return nil, gitError(err)
	}
	if err := q(ctx).DropDeletedBranch(ctx, db.DropDeletedBranchParams{RepoID: t.RepoID, Name: t.Name}); err != nil {
		return nil, internalError(err)
	}
	return api.RestoreBranch200JSONResponse{Name: req.Branch, Commit: t.CommitID}, nil
}

func (s *Server) RenameBranch(ctx context.Context, req api.RenameBranchRequestObject) (api.RenameBranchResponseObject, error) {
	if !validBranch(req.Body.NewName) {
		return nil, problem(http.StatusBadRequest, "invalid_request", "Invalid branch name.")
	}
	r := s.repoFrom(ctx)
	c, ok, err := s.git.Branch(ctx, r.ID, req.Branch)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return nil, notFound()
	}
	// One ref transaction: the new name must be absent and the old one
	// unmoved.
	err = s.git.UpdateRefs(ctx, r.ID, RefUpdate{Name: req.Body.NewName, New: c}, RefUpdate{Name: req.Branch, Old: c})
	if errors.Is(err, ErrRefConflict) {
		return nil, problem(http.StatusConflict, "exists", "A branch with the new name exists.")
	}
	if err != nil {
		return nil, gitError(err)
	}
	if r.DefaultBranch == req.Branch {
		if err := q(ctx).SetDefaultBranch(ctx, db.SetDefaultBranchParams{ID: uuid.MustParse(r.ID), DefaultBranch: req.Body.NewName,
			Now: s.now()}); err != nil {
			return nil, internalError(err)
		}
		if err := s.git.SetHead(ctx, r.ID, req.Body.NewName); err != nil {
			return nil, gitError(err)
		}
	}
	return api.RenameBranch200JSONResponse{Name: req.Body.NewName, Commit: c}, nil
}

// --- not built yet ---

func notImplemented() error {
	return problem(http.StatusNotImplemented, "not_implemented", "Not built yet.")
}

func (s *Server) CreateUserRepository(context.Context, api.CreateUserRepositoryRequestObject) (api.CreateUserRepositoryResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) TransferRepository(context.Context, api.TransferRepositoryRequestObject) (api.TransferRepositoryResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) CancelRepositoryTransfer(context.Context, api.CancelRepositoryTransferRequestObject) (api.CancelRepositoryTransferResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) AcceptRepositoryTransfer(context.Context, api.AcceptRepositoryTransferRequestObject) (api.AcceptRepositoryTransferResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) RejectRepositoryTransfer(context.Context, api.RejectRepositoryTransferRequestObject) (api.RejectRepositoryTransferResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) ListForks(context.Context, api.ListForksRequestObject) (api.ListForksResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) CreateFork(context.Context, api.CreateForkRequestObject) (api.CreateForkResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) GetTopics(context.Context, api.GetTopicsRequestObject) (api.GetTopicsResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) ReplaceTopics(context.Context, api.ReplaceTopicsRequestObject) (api.ReplaceTopicsResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) GetProperties(context.Context, api.GetPropertiesRequestObject) (api.GetPropertiesResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) ReplaceProperties(context.Context, api.ReplacePropertiesRequestObject) (api.ReplacePropertiesResponseObject, error) {
	return nil, notImplemented()
}
func (s *Server) SyncForkBranch(context.Context, api.SyncForkBranchRequestObject) (api.SyncForkBranchResponseObject, error) {
	return nil, notImplemented()
}
