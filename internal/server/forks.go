package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Forks (00043). A fork is a repo with fork_of, made by gitdb's ForkRepo,
// sharing its network's object pool. Pull requests from a fork into its
// network's repos mirror their head into the base as refs/pull/N/head.

// createForkOp names a fork's idempotency keys.
const createForkOp = "createFork"

func (s *Server) CreateFork(ctx context.Context, req api.CreateForkRequestObject) (api.CreateForkResponseObject, error) {
	p := principalFrom(ctx)
	src := s.repoFrom(ctx)
	b := api.CreateFork{DefaultBranchOnly: true}
	if req.Body != nil {
		b = *req.Body
	}
	// A fork is another repo, with its own patterns: an agent's would
	// hold the files this one hides.
	if hid, err := s.hidden(ctx); err != nil {
		return nil, err
	} else if hid != nil {
		return nil, problem(http.StatusForbidden, "hidden_from_agents", "This repository hides files from agents, so an agent can't fork it.")
	}
	reply := func(r *repoRow) api.CreateForkResponseObject { return api.CreateFork202JSONResponse(s.toAPI(r)) }
	key := string(req.Params.IdempotencyKey)
	if key != "" {
		id, err := q(ctx).GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{PrincipalID: uuid.MustParse(p.ID), Key: key, Operation: createForkOp})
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
	// Into the org named, or with none the caller's own namespace.
	var orgID uuid.UUID
	into := b.Organization
	if into == "" {
		into = p.Login
		if cred := credentialFrom(ctx); cred != nil && cred.Perms != nil && !slices.Contains(cred.Perms, "user.repos.create") {
			return nil, &Problem{Status: http.StatusForbidden, Code: "forbidden", Title: "Forbidden",
				Detail: "Forking into your own namespace needs user.repos.create; or name an organization."}
		}
		id, err := s.personalOrg(ctx)
		if err != nil {
			return nil, err
		}
		orgID = id
	} else {
		org, err := q(ctx).AuthorizeOrg(ctx, b.Organization)
		if store.NotFound(err) {
			return nil, problem(http.StatusNotFound, "not_found", "No org "+b.Organization+".")
		}
		if err != nil {
			return nil, internalError(err)
		}
		if !slices.Contains(org.Effective, "org.repos.create") {
			return nil, &Problem{Status: http.StatusForbidden, Code: "forbidden", Title: "Forbidden",
				Detail: "Forking into " + b.Organization + " needs org.repos.create there."}
		}
		orgID = org.OrgID
	}
	name := b.Name
	if name == "" {
		name = src.Name
	}
	if err := checkRepoName(name); err != nil {
		return nil, err
	}
	root := uuid.MustParse(src.ID)
	if src.ForkRoot != nil {
		root = *src.ForkRoot
	}
	id := uuid.New()
	if err := q(ctx).CreateFork(ctx, db.CreateForkParams{ID: id, OrgID: orgID, Name: name, Description: src.Description,
		Visibility: src.Visibility, DefaultBranch: src.DefaultBranch, ObjectFormat: src.ObjectFormat, Now: s.now(),
		Src: uuid.MustParse(src.ID), Root: root}); err != nil {
		if store.IsUniqueViolation(err, "repos_live_name") {
			return nil, problem(http.StatusConflict, "name_taken", "A repository with that name exists in "+into+".")
		}
		return nil, internalError(err)
	}
	row, err := q(ctx).GetRepo(ctx, id)
	if err != nil {
		return nil, internalError(err)
	}
	fork := fromGetRepo(row)
	// Not public, and in another enterprise: the fork is private there.
	if fork.Enterprise != src.Enterprise && src.Visibility != "public" && fork.Visibility != "private" {
		if fork, err = s.setVisibility(ctx, fork, "private"); err != nil {
			return nil, err
		}
	}
	if key != "" {
		if err := q(ctx).PutIdempotencyKey(ctx, db.PutIdempotencyKeyParams{PrincipalID: uuid.MustParse(p.ID), Key: key,
			Operation: createForkOp, ResourceID: id}); err != nil {
			return nil, internalError(err)
		}
	}
	// gitdb last, as the service account: see createRepo.
	gctx := AsService(ctx)
	if fork.OwnerUser != nil {
		if err := s.personalOrgInGitdb(gctx, fork.GitdbOrg); err != nil {
			return nil, gitError(err)
		}
	}
	gid, err := s.git.Fork(gctx, src.key(), fork.ID, fork.GitdbOrg, GitdbName(fork.Name))
	if err != nil {
		return nil, gitError(err)
	}
	if err := q(ctx).SetRepoGitdbID(ctx, db.SetRepoGitdbIDParams{ID: id, GitdbID: gid}); err != nil {
		return nil, internalError(err)
	}
	fork.GitdbID = gid
	if b.DefaultBranchOnly {
		if err := s.onlyDefault(gctx, fork); err != nil {
			return nil, err
		}
	}
	// The source by id only: not everyone who sees the fork sees it.
	emitRepo(ctx, "repo.forked", fork, map[string]any{"source": map[string]any{"id": src.ID}})
	st := stateFrom(ctx)
	st.resource = "repo:" + fork.ID
	st.detail = map[string]any{"source": src.ID, "fork": fork.Owner + "/" + fork.Name}
	return reply(fork), nil
}

// setVisibility sets a new repo's visibility.
func (s *Server) setVisibility(ctx context.Context, r *repoRow, v string) (*repoRow, error) {
	updated, err := q(ctx).UpdateRepo(ctx, db.UpdateRepoParams{ID: uuid.MustParse(r.ID), Version: r.Version, Visibility: &v, Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	return fromRepo(updated, r.Owner, r.GitdbOrg, r.OwnerUser), nil
}

// onlyDefault deletes a new fork's branches but its default.
func (s *Server) onlyDefault(ctx context.Context, r *repoRow) error {
	var del []RefUpdate
	token := ""
	for {
		refs, next, err := s.git.ListBranches(ctx, r.key(), token, 100)
		if err != nil {
			return gitError(err)
		}
		for _, b := range refs {
			if b.Name != r.DefaultBranch {
				del = append(del, RefUpdate{Name: b.Name, Old: b.Commit})
			}
		}
		if next == "" {
			break
		}
		token = next
	}
	if len(del) == 0 {
		return nil
	}
	if err := s.git.UpdateRefs(ctx, r.key(), del...); err != nil {
		return gitError(err)
	}
	return nil
}

func (s *Server) ListForks(ctx context.Context, req api.ListForksRequestObject) (api.ListForksResponseObject, error) {
	src := s.repoFrom(ctx)
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	owner, name, _ := strings.Cut(after, "/")
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListForks(ctx, db.ListForksParams{Src: ptrUUID(src.ID), AfterOwner: owner, AfterName: name, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.RepositoryPage{Items: []api.Repository{}}
	for i, row := range rows {
		if i == limit {
			last := page.Items[limit-1]
			page.NextCursor = encodeCursor(last.Owner.Login + "/" + last.Name)
			break
		}
		page.Items = append(page.Items, s.toAPI(fromGetRepo(db.GetRepoRow(row))))
	}
	if req.Params.Count {
		n, err := q(ctx).CountForks(ctx, ptrUUID(src.ID))
		if err != nil {
			return nil, internalError(err)
		}
		total := int(n)
		page.TotalCount = &total
	}
	return api.ListForks200JSONResponse(page), nil
}

func ptrUUID(id string) *uuid.UUID {
	u := uuid.MustParse(id)
	return &u
}

// upstream is a fork's source, as the caller sees it.
func upstream(ctx context.Context, r *repoRow) (*repoRow, error) {
	if r.ForkOf == nil {
		return nil, problem(http.StatusConflict, "not_fork", r.Owner+"/"+r.Name+" isn't a fork.")
	}
	row, err := q(ctx).GetRepo(ctx, *r.ForkOf)
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "The upstream is gone, or you can't read it.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	if row.DeletedAt != nil {
		return nil, problem(http.StatusNotFound, "not_found", "The upstream is gone, or you can't read it.")
	}
	return fromGetRepo(row), nil
}

func (s *Server) SyncForkBranch(ctx context.Context, req api.SyncForkBranchRequestObject) (api.SyncForkBranchResponseObject, error) {
	r := s.repoFrom(ctx)
	up, err := upstream(ctx, r)
	if err != nil {
		return nil, err
	}
	tip, ok, err := s.git.Branch(ctx, r.key(), req.Branch)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return nil, notFound()
	}
	upTip, ok, err := s.git.Branch(ctx, up.key(), req.Branch)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return nil, problem(http.StatusNotFound, "not_found", "The upstream has no branch "+req.Branch+".")
	}
	out := api.SyncResult{Branch: req.Branch, Commit: tip}
	if tip == upTip {
		return api.SyncForkBranch200JSONResponse(out), nil
	}
	if err := s.checkRules(ctx, r, fullRef(req.Branch), rules.Update, "syncForkBranch"); err != nil {
		return nil, err
	}
	// The fork's tip is in the upstream when this fast-forwards: compare there.
	if err := s.linearCheckIn(ctx, r, up.key(), fullRef(req.Branch), string(api.MergeMethodFastForward), tip, upTip,
		"syncForkBranch"); err != nil {
		return nil, err
	}
	sha, err := s.git.Merge(ctx, r.key(), Merge{Target: req.Branch, ExpectedTarget: tip, Source: upTip, Method: "fast_forward",
		Author: authorOf(principalFrom(ctx), s.now()), SourceRepo: new(up.key())})
	if _, ok := errors.AsType[*MergeConflict](err); ok {
		return nil, problem(http.StatusConflict, "diverged", req.Branch+" has commits the upstream's doesn't: merge it instead.")
	}
	if err != nil {
		return nil, mergeProblem(err, req.Branch)
	}
	s.giveLFS(ctx, up.key(), r.key(), tip, sha)
	out.Commit, out.FastForwarded = sha, true
	stateFrom(ctx).detail = map[string]any{"branch": req.Branch, "from": tip, "to": sha, "upstream": up.ID}
	return api.SyncForkBranch200JSONResponse(out), nil
}
