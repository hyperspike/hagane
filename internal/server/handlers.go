package server

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

var _ api.StrictServerInterface = (*Server)(nil)

// repoRow is a repo as the handlers use it.
type repoRow struct {
	ID, Enterprise, OrgID, Owner, GitdbOrg, Name, Description string
	Visibility, DefaultBranch, ObjectFormat                   string
	Archived, IsTemplate                                      bool
	Version                                                   int64
	GitdbID                                                   int64 // 0 until gitdb has it
	Topics                                                    []string
	Created, Updated, DeletedAt                               time.Time
	ForkOf, ForkRoot                                          *uuid.UUID
	RestoreIncomplete                                         bool
	// OwnerUser is the user a personal repo is owned by: its org is their
	// personal org (see 00074). Nil for an org's repo.
	OwnerUser *uuid.UUID
}

func fromRepo(r db.Repo, owner, gitdbOrg string, ownerUser *uuid.UUID) *repoRow {
	out := &repoRow{
		ID: r.ID.String(), Enterprise: r.EnterpriseID.String(), OrgID: r.OrgID.String(), Owner: owner, GitdbOrg: gitdbOrg, OwnerUser: ownerUser,
		Name: r.Name, Description: r.Description, Visibility: r.Visibility, DefaultBranch: r.DefaultBranch,
		ObjectFormat: r.ObjectFormat, Archived: r.Archived, IsTemplate: r.IsTemplate, Version: r.Version, Created: r.CreatedAt, Updated: r.UpdatedAt,
		Topics: r.Topics, ForkOf: r.ForkOf, ForkRoot: r.ForkRoot, RestoreIncomplete: r.RestoreIncompleteAt != nil,
	}
	if r.DeletedAt != nil {
		out.DeletedAt = *r.DeletedAt
	}
	if r.GitdbID != nil {
		out.GitdbID = *r.GitdbID
	}
	return out
}

// ownerRef is the repo's owner: its org, or for a personal repo its user.
func (r *repoRow) ownerRef() api.OwnerRef {
	if r.OwnerUser != nil {
		return api.OwnerRef{Id: *r.OwnerUser, Login: r.Owner, Kind: api.OwnerRefKindUser}
	}
	return api.OwnerRef{Id: uuid.MustParse(r.OrgID), Login: r.Owner, Kind: api.OwnerRefKindOrg}
}

func (r *repoRow) key() RepoKey { return RepoKey{ID: r.ID, GitdbID: r.GitdbID} }

// GitdbName is a live repo's name in gitdb: gitdb names are lowercase, and
// Hagane's are unique case-insensitively among live repos.
func GitdbName(name string) string { return strings.ToLower(name) }

// tombstone is a soft-deleted repo's name in gitdb, which frees its own.
func tombstone(id string) string { return "deleted-" + id }

// renameRedirect is how long gitdb keeps an old name working after a
// rename (clones, fetches, pushes and API calls by it).
const renameRedirect = 30 * 24 * time.Hour

func fromGetRepo(r db.GetRepoRow) *repoRow {
	return fromRepo(db.Repo{ID: r.ID, EnterpriseID: r.EnterpriseID, OrgID: r.OrgID, Name: r.Name, Description: r.Description,
		Visibility: r.Visibility, DefaultBranch: r.DefaultBranch, ObjectFormat: r.ObjectFormat, Archived: r.Archived, IsTemplate: r.IsTemplate,
		Version: r.Version, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, DeletedAt: r.DeletedAt, GitdbID: r.GitdbID, Topics: r.Topics,
		ForkOf: r.ForkOf, ForkRoot: r.ForkRoot, RestoreIncompleteAt: r.RestoreIncompleteAt},
		r.OwnerLogin, r.GitdbOrg, r.OwnerUser)
}

func (s *Server) repoFrom(ctx context.Context) *repoRow {
	r, _ := ctx.Value(repoKey).(*repoRow)
	return r
}

func (s *Server) toAPI(r *repoRow) api.Repository {
	var clone, sshURL string
	if s.gitURL != "" {
		clone = s.gitURL + "/" + r.Owner + "/" + r.Name + ".git"
	}
	if s.sshURL != "" && r.GitdbOrg != "" {
		// SSH reaches gitdb itself, which names a repo by its gitdb org.
		sshURL = s.sshURL + "/" + r.GitdbOrg + "/" + GitdbName(r.Name) + ".git"
	}
	return api.Repository{
		CloneUrl:          clone,
		SshUrl:            sshURL,
		PackageName:       s.packageRef(r.Owner, r.Name, ""),
		Id:                uuid.MustParse(r.ID),
		EnterpriseId:      uuid.MustParse(r.Enterprise),
		Owner:             r.ownerRef(),
		Name:              r.Name,
		FullName:          r.Owner + "/" + r.Name,
		Description:       r.Description,
		Visibility:        api.Visibility(r.Visibility),
		DefaultBranch:     r.DefaultBranch,
		ObjectFormat:      api.RepositoryObjectFormat(r.ObjectFormat),
		Archived:          r.Archived,
		IsTemplate:        r.IsTemplate,
		Topics:            r.Topics,
		RestoreIncomplete: r.RestoreIncomplete,
		DeletedAt:         r.DeletedAt,
		CreatedAt:         r.Created,
		UpdatedAt:         r.Updated,
		ForkOf:            deref(r.ForkOf),
	}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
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

// pageOf32 is pageOffset for the queries that take the offset as an int32.
func pageOf32(cursor string) (int32, error) {
	n, err := pageOffset(cursor)
	return int32(n), err // #nosec G115 -- pageOffset caps n at maxPageOffset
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
	body := s.toAPI(r)
	body.ViewerPermissions = repoPermissions(viewerPermissions(ctx))
	return api.GetRepository200JSONResponse{Body: body, Headers: api.GetRepository200ResponseHeaders{ETag: etag(r)}}, nil
}

func (s *Server) GetRepositoryById(ctx context.Context, _ api.GetRepositoryByIdRequestObject) (api.GetRepositoryByIdResponseObject, error) {
	r := s.repoFrom(ctx)
	body := s.toAPI(r)
	body.ViewerPermissions = repoPermissions(viewerPermissions(ctx))
	return api.GetRepositoryById200JSONResponse{Body: body, Headers: api.GetRepositoryById200ResponseHeaders{ETag: etag(r)}}, nil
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
		Need: need, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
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
	r, err := s.createRepo(ctx, createRepoOp, string(req.Params.IdempotencyKey), *req.Body, func() (uuid.UUID, error) {
		org, err := q(ctx).AuthorizeOrg(ctx, req.Org)
		if err != nil {
			return uuid.Nil, internalError(err)
		}
		return org.OrgID, nil
	})
	if err != nil {
		return nil, err
	}
	return api.CreateOrgRepository201JSONResponse{Body: s.toAPI(r), Headers: api.CreateOrgRepository201ResponseHeaders{ETag: etag(r)}}, nil
}

// createRepo makes a repo in the org owner names, once per idempotency key
// (a replay answers with the repo made the first time).
func (s *Server) createRepo(ctx context.Context, op, key string, b api.CreateRepository, owner func() (uuid.UUID, error)) (*repoRow, error) {
	p := principalFrom(ctx)
	if key != "" {
		id, err := q(ctx).GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{PrincipalID: uuid.MustParse(p.ID), Key: key, Operation: op})
		switch {
		case err == nil:
			row, err := q(ctx).GetRepo(ctx, id)
			if err != nil {
				return nil, internalError(err)
			}
			stateFrom(ctx).replayed = true
			return fromGetRepo(row), nil
		case !store.NotFound(err):
			return nil, internalError(err)
		}
	}
	// Spec defaults (visibility, default_branch, object_format) are filled in
	// by the request validator before the body reaches the handler.
	if b.ObjectFormat != "sha1" {
		return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "gitdb stores SHA-1 repos only, for now.",
			Errors: []FieldError{{Field: "object_format", Message: "only sha1 is supported"}}}
	}
	if err := checkRepoName(b.Name); err != nil {
		return nil, err
	}
	orgID, err := owner()
	if err != nil {
		return nil, err
	}
	// A template's files are read before anything is made, so a template
	// too large for one commit leaves nothing behind.
	var tmpl *templateFiles
	if b.Template != "" {
		if b.AutoInit {
			return nil, invalid("template", "A repo from a template starts with its files, so not with auto_init too.")
		}
		if tmpl, err = s.readTemplate(ctx, b.Template); err != nil {
			return nil, err
		}
	}
	id := uuid.New()
	err = q(ctx).CreateRepo(ctx, db.CreateRepoParams{
		ID: id, OrgID: orgID, Name: b.Name, Description: b.Description, Visibility: string(b.Visibility),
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
			Operation: op, ResourceID: id}); err != nil {
			return nil, internalError(err)
		}
	}
	// gitdb last, so a refusal above leaves nothing behind there. If the
	// commit fails after this, gitdb holds a repo with no row: a reconciler
	// sweep will remove those (not built yet). As the service account: see
	// AsService.
	if created.OwnerUser != nil {
		if err := s.personalOrgInGitdb(AsService(ctx), created.GitdbOrg); err != nil {
			return nil, gitError(err)
		}
	}
	gid, err := s.git.CreateRepo(AsService(ctx), NewRepo{ID: created.ID, Org: created.GitdbOrg, Name: GitdbName(created.Name),
		ObjectFormat: created.ObjectFormat, DefaultBranch: created.DefaultBranch, AutoInit: b.AutoInit, Author: authorOf(p, s.now())})
	if err != nil {
		return nil, gitError(err)
	}
	if err := q(ctx).SetRepoGitdbID(ctx, db.SetRepoGitdbIDParams{ID: id, GitdbID: gid}); err != nil {
		return nil, internalError(err)
	}
	created.GitdbID = gid
	if tmpl != nil && len(tmpl.changes) > 0 {
		// As the service account too: gitdb asks Hagane about the caller,
		// and this transaction's repo isn't there for anyone else to see
		// until it commits, so as the caller it's refused as not found.
		if _, err := s.git.CommitFiles(AsService(ctx), created.key(), Commit{Branch: created.DefaultBranch, Author: authorOf(p, s.now()),
			Message: "Initial commit\n\nFrom the template " + tmpl.name + " at " + tmpl.commit + ".", Changes: tmpl.changes}); err != nil {
			return nil, gitError(err)
		}
	}
	emitRepo(ctx, "repo.created", created, nil)
	st := stateFrom(ctx)
	st.resource = "repo:" + created.ID
	if tmpl != nil {
		st.detail = map[string]any{"template": tmpl.name, "template_id": tmpl.id, "template_commit": tmpl.commit, "files": len(tmpl.changes)}
	}
	return created, nil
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
	if b.Name != nil {
		if err := checkRepoName(*b.Name); err != nil {
			return nil, err
		}
	}
	if b.DefaultBranch != nil {
		if _, ok, err := s.git.Branch(ctx, r.key(), *b.DefaultBranch); err != nil {
			return nil, gitError(err)
		} else if !ok {
			return nil, &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "default_branch must exist.",
				Errors: []FieldError{{Field: "default_branch", Message: "no such branch"}}}
		}
	}
	arg := db.UpdateRepoParams{ID: uuid.MustParse(r.ID), Version: r.Version, Now: s.now(),
		Name: b.Name, Description: b.Description, DefaultBranch: b.DefaultBranch, Archived: b.Archived, IsTemplate: b.IsTemplate}
	if b.Visibility != nil {
		v := string(*b.Visibility)
		arg.Visibility = &v
		// Making a repo public is risky (step-up-ssf-dbsc.md §1).
		if v == "public" && r.Visibility != "public" {
			if err := s.requireStepUp(ctx); err != nil {
				return nil, err
			}
		}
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
	if b.Name != nil && GitdbName(*b.Name) != GitdbName(r.Name) {
		if err := s.git.RenameRepo(ctx, r.key(), GitdbName(*b.Name), renameRedirect); err != nil {
			return nil, gitError(err)
		}
		if err := s.wikiFollow(ctx, r, GitdbName(*b.Name), true); err != nil {
			return nil, err
		}
	}
	if b.DefaultBranch != nil && *b.DefaultBranch != r.DefaultBranch {
		if err := s.git.SetHead(ctx, r.key(), *b.DefaultBranch); err != nil {
			return nil, gitError(err)
		}
		// The planning file moves to the new default branch's graph.
		if err := s.queueGraphPlanning(ctx, q(ctx), uuid.MustParse(r.ID), nil, 0, false); err != nil {
			return nil, internalError(err)
		}
		s.wakeGraphPlanning()
	}
	out := fromRepo(updated, r.Owner, r.GitdbOrg, r.OwnerUser)
	if out.Name != r.Name {
		emitRepo(ctx, "repo.renamed", out, map[string]any{"from": r.Name})
	}
	if out.Visibility != r.Visibility {
		emitRepo(ctx, "repo.visibility_changed", out, map[string]any{"from": r.Visibility})
	}
	if out.Archived != r.Archived {
		typ := "repo.unarchived"
		if out.Archived {
			typ = "repo.archived"
		}
		emitRepo(ctx, typ, out, nil)
	}
	return api.UpdateRepository200JSONResponse{Body: s.toAPI(out), Headers: api.UpdateRepository200ResponseHeaders{ETag: etag(out)}}, nil
}

func (s *Server) DeleteRepository(ctx context.Context, _ api.DeleteRepositoryRequestObject) (api.DeleteRepositoryResponseObject, error) {
	r := s.repoFrom(ctx)
	// The repos whose planning files name its issues leave them out.
	if err := s.queueGraphPlanning(ctx, q(ctx), uuid.MustParse(r.ID), nil, 0, true); err != nil {
		return nil, internalError(err)
	}
	s.wakeGraphPlanning()
	if err := q(ctx).SoftDeleteRepo(ctx, db.SoftDeleteRepoParams{ID: uuid.MustParse(r.ID), Now: s.now()}); err != nil {
		return nil, internalError(err)
	}
	// Free the name in gitdb too, with no redirect: a new repo may take it.
	if err := s.git.RenameRepo(ctx, r.key(), tombstone(r.ID), 0); err != nil {
		return nil, gitError(err)
	}
	if err := s.wikiFollow(ctx, r, tombstone(r.ID), false); err != nil {
		return nil, err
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
	if err := s.git.RenameRepo(ctx, r.key(), GitdbName(r.Name), 0); err != nil {
		return nil, gitError(err)
	}
	if err := s.wikiFollow(ctx, r, GitdbName(r.Name), false); err != nil {
		return nil, err
	}
	// Its issues may be named again by the repos whose issues link to
	// them, and its own planning is written again.
	if err := s.queueGraphPlanning(ctx, q(ctx), uuid.MustParse(r.ID), nil, 0, true); err != nil {
		return nil, internalError(err)
	}
	s.wakeGraphPlanning()
	return api.RestoreRepository200JSONResponse(s.toAPI(fromRepo(restored, r.Owner, r.GitdbOrg, r.OwnerUser))), nil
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
		rows, err := q(ctx).ListDeletedBranches(ctx, db.ListDeletedBranchesParams{RepoID: uuid.MustParse(r.ID), After: after, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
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
	// after is gitdb's page token here: the cursor wraps it.
	refs, next, err := s.git.ListBranches(ctx, r.key(), after, limit)
	if err != nil {
		return nil, gitError(err)
	}
	for _, b := range refs {
		page.Items = append(page.Items, api.Branch{Name: b.Name, Commit: b.Commit, Protected: b.Name == r.DefaultBranch})
	}
	if next != "" {
		page.NextCursor = encodeCursor(next)
	}
	return api.ListBranches200JSONResponse(page), nil
}

func (s *Server) GetBranch(ctx context.Context, req api.GetBranchRequestObject) (api.GetBranchResponseObject, error) {
	r := s.repoFrom(ctx)
	c, ok, err := s.git.Branch(ctx, r.key(), req.Branch)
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
	commit, ok, err := s.git.Branch(ctx, r.key(), b.From)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		if !commitID.MatchString(b.From) {
			return nil, problem(http.StatusBadRequest, "no_such_ref", "from must be a branch or a full commit id.")
		}
		commit = b.From
	}
	if err := s.checkRules(ctx, r, fullRef(b.Name), rules.Create, "createBranch"); err != nil {
		return nil, err
	}
	if err := s.linearPlace(ctx, r, fullRef(b.Name), commit, "createBranch"); err != nil {
		return nil, err
	}
	// Old "" means the branch must not exist: gitdb's CAS refuses otherwise.
	err = s.git.UpdateRefs(ctx, r.key(), RefUpdate{Name: b.Name, New: commit})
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
	c, ok, err := s.git.Branch(ctx, r.key(), req.Branch)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return nil, notFound()
	}
	if req.Branch == r.DefaultBranch {
		return nil, problem(http.StatusConflict, "default_branch", "The default branch can't be deleted.")
	}
	if err := s.checkRules(ctx, r, fullRef(req.Branch), rules.Delete, "deleteBranch"); err != nil {
		return nil, err
	}
	// The tombstone first: if gitdb refuses, the transaction rolls it back.
	if err := q(ctx).PutDeletedBranch(ctx, db.PutDeletedBranchParams{RepoID: uuid.MustParse(r.ID), Name: req.Branch,
		CommitID: c, DeletedAt: s.now()}); err != nil {
		return nil, internalError(err)
	}
	if err := s.git.UpdateRefs(ctx, r.key(), RefUpdate{Name: req.Branch, Old: c}); err != nil {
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
	if err := s.checkRules(ctx, r, fullRef(req.Branch), rules.Create, "restoreBranch"); err != nil {
		return nil, err
	}
	if err := s.linearPlace(ctx, r, fullRef(req.Branch), t.CommitID, "restoreBranch"); err != nil {
		return nil, err
	}
	err = s.git.UpdateRefs(ctx, r.key(), RefUpdate{Name: req.Branch, New: t.CommitID})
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
	c, ok, err := s.git.Branch(ctx, r.key(), req.Branch)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return nil, notFound()
	}
	// gitdb sees the service account here, so the rules are checked now: a
	// rename deletes the old name and creates the new one.
	if err := s.checkRules(ctx, r, fullRef(req.Branch), rules.Delete, "renameBranch"); err != nil {
		return nil, err
	}
	if err := s.checkRules(ctx, r, fullRef(req.Body.NewName), rules.Create, "renameBranch"); err != nil {
		return nil, err
	}
	if err := s.linearPlace(ctx, r, fullRef(req.Body.NewName), c, "renameBranch"); err != nil {
		return nil, err
	}
	// As the service account: see AsService.
	gctx := AsService(ctx)
	created := RefUpdate{Name: req.Body.NewName, New: c}
	conflict := func(err error) error {
		if errors.Is(err, ErrRefConflict) {
			return problem(http.StatusConflict, "exists", "A branch with the new name exists.")
		}
		return gitError(err)
	}
	if r.DefaultBranch != req.Branch {
		// One ref transaction: the new name must be absent and the old one
		// unmoved.
		if err := s.git.UpdateRefs(gctx, r.key(), created, RefUpdate{Name: req.Branch, Old: c}); err != nil {
			return nil, conflict(err)
		}
		return api.RenameBranch200JSONResponse{Name: req.Body.NewName, Commit: c}, renamePulls(ctx, r, req.Branch, req.Body.NewName)
	}
	// gitdb, as git, won't delete the branch HEAD names, so the default
	// branch moves in three steps: the new branch, HEAD, then the old
	// branch. A failure undoes the steps before it, as far as it can.
	if err := q(ctx).SetDefaultBranch(ctx, db.SetDefaultBranchParams{ID: uuid.MustParse(r.ID), DefaultBranch: req.Body.NewName,
		Now: s.now()}); err != nil {
		return nil, internalError(err)
	}
	if err := s.git.UpdateRefs(gctx, r.key(), created); err != nil {
		return nil, conflict(err)
	}
	undo := func(head bool) {
		uctx := context.WithoutCancel(gctx)
		if head {
			if err := s.git.SetHead(uctx, r.key(), req.Branch); err != nil {
				slog.Error("rename branch: put HEAD back", "repo", r.ID, "branch", req.Branch, "err", err)
				return // the new branch is HEAD's: leave it
			}
		}
		if err := s.git.UpdateRefs(uctx, r.key(), RefUpdate{Name: req.Body.NewName, Old: c}); err != nil {
			slog.Error("rename branch: remove the new branch", "repo", r.ID, "branch", req.Body.NewName, "err", err)
		}
	}
	if err := s.git.SetHead(gctx, r.key(), req.Body.NewName); err != nil {
		undo(false)
		return nil, gitError(err)
	}
	if err := s.git.UpdateRefs(gctx, r.key(), RefUpdate{Name: req.Branch, Old: c}); err != nil {
		undo(true)
		if errors.Is(err, ErrRefConflict) {
			return nil, problem(http.StatusConflict, "moved", "The branch moved while it was renamed. Try again.")
		}
		return nil, gitError(err)
	}
	return api.RenameBranch200JSONResponse{Name: req.Body.NewName, Commit: c}, renamePulls(ctx, r, req.Branch, req.Body.NewName)
}

// --- not built yet ---

func notImplemented() error {
	return problem(http.StatusNotImplemented, "not_implemented", "Not built yet.")
}

// checkRepoName refuses what gitdb would, beyond the spec's pattern.
func checkRepoName(n string) error {
	l := strings.ToLower(n)
	if strings.Contains(n, "..") || strings.HasSuffix(n, ".") || strings.HasSuffix(l, ".git") || strings.HasSuffix(l, ".wiki") {
		return &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "Invalid repository name.",
			Errors: []FieldError{{Field: "name", Message: "no \"..\", and not ending in \".\", \".git\" or \".wiki\" (a wiki's)"}}}
	}
	return nil
}

// authorOf is the signature of a commit Hagane makes for p (auto_init).
// Users have no email in Hagane yet, so it is a no-reply address.
func authorOf(p *Principal, now time.Time) api.Signature {
	return api.Signature{Name: p.Login, Email: p.Login + "@users.noreply.hagane.invalid", Date: now}
}
