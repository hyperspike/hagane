package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Pull requests from forks (00043). The head is a branch of another repo
// in the base's fork network. Hagane mirrors its tip into the base as
// refs/pull/N/head, as Hagane's service account, whenever it reads the
// head, so compare, review and merge work in the base alone. Writes to the
// head (updating the branch, applying suggestions) go to the fork as the
// caller, and need what writing there needs.
//
// One imported from another forge has its head there, in no repo here:
// refs/pull/N/head, which the import brought, is all there is of it. It is
// reviewed and merged like any other, and can't be pushed to.

func pullRef(n int64) string { return "refs/pull/" + strconv.FormatInt(n, 10) + "/head" }

// headRepo is where a pull request's head branch is.
type headRepo struct {
	key   RepoKey
	cross bool
	name  string // owner/name, for a fork
	gone  bool   // a fork that is gone
}

func (s *Server) headRepoOf(ctx context.Context, sc scope, p db.Pull) (headRepo, error) {
	if !p.CrossRepo {
		return headRepo{key: sc.repo.key()}, nil
	}
	rows, err := q(ctx).PullHeadRepos(ctx, []uuid.UUID{p.IssueID})
	if err != nil {
		return headRepo{}, internalError(err)
	}
	if len(rows) == 0 || rows[0].GitdbID == 0 {
		return headRepo{cross: true, gone: true}, nil
	}
	r := rows[0]
	return headRepo{key: RepoKey{ID: r.RepoID.String(), GitdbID: r.GitdbID}, cross: true, name: r.OwnerLogin + "/" + r.Name}, nil
}

// headTip is the head branch's tip ("" when it, or its repo, is gone),
// mirrored into the base for a fork's.
func (s *Server) headTip(ctx context.Context, sc scope, number int64, p db.Pull) (string, error) {
	h, err := s.headRepoOf(ctx, sc, p)
	if err != nil {
		return "", err
	}
	if h.gone {
		if !p.Imported {
			return "", nil
		}
		tip, _, err := s.git.Ref(AsService(ctx), sc.repo.key(), pullRef(number))
		if err != nil {
			return "", gitError(err)
		}
		return tip, nil
	}
	if !h.cross {
		tip, _, err := s.git.Branch(ctx, h.key, p.HeadRef)
		if err != nil {
			return "", gitError(err)
		}
		return tip, nil
	}
	// The fork may be private to the base's readers: its tip is the
	// service account's to read, and shows only through the base.
	tip, ok, err := s.git.Branch(AsService(ctx), h.key, p.HeadRef)
	if err != nil {
		return "", gitError(err)
	}
	if !ok {
		return "", nil
	}
	if p.MergedAt == nil {
		if err := s.mirror(ctx, sc, number, h, p.BaseSha, tip); err != nil {
			return "", err
		}
	}
	return tip, nil
}

// mirror points the base's refs/pull/N/head at tip, from the head's repo.
func (s *Server) mirror(ctx context.Context, sc scope, number int64, h headRepo, base, tip string) error {
	return s.mirrorRef(ctx, sc.repo.key(), number, h.key, base, tip)
}

// mirrorRef is mirror, by the repos' keys; baseSHA is the pull request's
// base. A fork's LFS files come too, those at the tip before the ref moves:
// once it has, nothing would look for them again.
func (s *Server) mirrorRef(ctx context.Context, base RepoKey, number int64, head RepoKey, baseSHA, tip string) error {
	gctx, ref := AsService(ctx), pullRef(number)
	cur, _, err := s.git.Ref(gctx, base, ref)
	if err != nil {
		return gitError(err)
	}
	if cur == tip {
		return nil
	}
	u := RefUpdate{Name: ref, Old: cur, New: tip, Full: true}
	if head != base {
		u.Source = &head // a fork's: copy in what the base lacks
		if err := s.carryLFS(gctx, head, base, head, tip, number); err != nil {
			slog.WarnContext(ctx, "lfs: a pull request's files", "repo", base.ID, "number", number, "err", err)
		}
	}
	err = s.git.UpdateRefs(gctx, base, u)
	if errors.Is(err, ErrRefConflict) {
		return nil // another request mirrored it meanwhile
	}
	if err != nil {
		return gitError(err)
	}
	if head != base {
		if err := s.carryPull(gctx, base, head, number, baseSHA, tip); err != nil {
			slog.WarnContext(ctx, "lfs: a pull request's earlier files", "repo", base.ID, "number", number, "err", err)
		}
	}
	return nil
}

// dropMirror removes a mirror that turned out not to be needed.
func (s *Server) dropMirror(ctx context.Context, sc scope, number int64, tip string) {
	if err := s.git.UpdateRefs(AsService(ctx), sc.repo.key(), RefUpdate{Name: pullRef(number), Old: tip, Full: true}); err != nil {
		slog.Warn("pulls: drop a mirrored head", "repo", sc.repo.ID, "number", number, "err", err)
	}
}

// forkHead is the repo a new pull request's head is in, from head_repo
// ("owner/name"): one of the base's fork network the caller can read.
func (s *Server) forkHead(ctx context.Context, sc scope, full string) (*repoRow, error) {
	owner, name, _ := strings.Cut(full, "/")
	row, err := q(ctx).RepoByName(ctx, db.RepoByNameParams{Owner: owner, Name: name})
	if store.NotFound(err) {
		return nil, &Problem{Status: http.StatusBadRequest, Code: "no_such_repo", Title: "Bad Request",
			Detail: "No repository " + full + " that you can read.", Errors: []FieldError{{Field: "head_repo", Message: full}}}
	}
	if err != nil {
		return nil, internalError(err)
	}
	r := fromGetRepo(db.GetRepoRow(row))
	if r.ID == sc.repo.ID {
		return nil, nil
	}
	root := func(x *repoRow) string {
		if x.ForkRoot != nil {
			return x.ForkRoot.String()
		}
		return x.ID
	}
	if root(r) != root(sc.repo) {
		return nil, &Problem{Status: http.StatusBadRequest, Code: "not_network", Title: "Bad Request",
			Detail: full + " isn't a fork of " + sc.repo.Owner + "/" + sc.repo.Name + "'s network.", Errors: []FieldError{{Field: "head_repo", Message: full}}}
	}
	if r.GitdbID == 0 {
		return nil, problem(http.StatusConflict, "not_ready", full+" isn't in gitdb yet.")
	}
	return r, nil
}

// headForWrite is the repo row to write a pull request's head in, as the
// caller: the base, or a fork they can write.
func (s *Server) headForWrite(ctx context.Context, sc scope, p db.Pull) (*repoRow, error) {
	if !p.CrossRepo {
		return sc.repo, nil
	}
	if p.HeadRepoID == nil && p.Imported {
		return nil, problem(http.StatusConflict, "head_imported", "The head came with an import and is in no repository here. Open a new pull request to change it.")
	}
	if p.HeadRepoID == nil {
		return nil, problem(http.StatusConflict, "head_missing", "The fork the head was in is gone.")
	}
	row, err := q(ctx).GetRepo(ctx, *p.HeadRepoID)
	if store.NotFound(err) {
		return nil, &Problem{Status: http.StatusForbidden, Code: "forbidden", Title: "Forbidden",
			Detail: "The head is in a fork you can't write."}
	}
	if err != nil {
		return nil, internalError(err)
	}
	return fromGetRepo(row), nil
}

// canPush says the caller holds repo.branches.write on r.
func (s *Server) canPush(ctx context.Context, sc scope, r *repoRow) (bool, error) {
	if r.ID == sc.repo.ID {
		return sc.has("repo.branches.write"), nil
	}
	perms, err := q(ctx).RequestRepoPerms(ctx, uuid.MustParse(r.ID))
	if err != nil {
		return false, internalError(err)
	}
	for _, x := range perms {
		if x == "repo.branches.write" {
			return true, nil
		}
	}
	return false, nil
}
