package server

import (
	"context"
	"log/slog"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Which other repos' Actions jobs may read a repo with their job's token
// (docs/design/s4-actions.md §5.1, 00007). The rule itself is the store's
// (hagane_job_cross_repos_perms), for the API and for git alike.

// actionsAccess is the repo's setting; none is a 404, for one who may not
// read the repo's Actions.
func actionsAccess(ctx context.Context, repo uuid.UUID) (api.ActionsAccess, error) {
	rows, err := q(ctx).ActionsAccess(ctx, repo)
	if err != nil {
		return api.ActionsAccess{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.ActionsAccess{}, notFound()
	}
	agents := rows[0].Agents
	return api.ActionsAccess{AccessLevel: api.ActionsAccessAccessLevel(rows[0].AccessLevel), Agents: &agents}, nil
}

func (s *Server) GetActionsAccess(ctx context.Context, _ api.GetActionsAccessRequestObject) (api.GetActionsAccessResponseObject, error) {
	out, err := actionsAccess(ctx, s.repoUUID(ctx))
	if err != nil {
		return nil, err
	}
	return api.GetActionsAccess200JSONResponse(out), nil
}

func (s *Server) SetActionsAccess(ctx context.Context, req api.SetActionsAccessRequestObject) (api.SetActionsAccessResponseObject, error) {
	level := req.Body.AccessLevel
	if level != api.ActionsAccessNone && level != api.ActionsAccessOrganization {
		return nil, invalid("access_level", "access_level is none or organization.")
	}
	repo := s.repoUUID(ctx)
	p, err := q(ctx).SetActionsAccess(ctx, db.SetActionsAccessParams{Repo: repo, Level: string(level), Agents: req.Body.Agents})
	if err != nil {
		return nil, internalError(err)
	}
	switch p {
	case "":
	case "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "Only the repo's admins choose this.")
	case "level":
		return nil, invalid("access_level", "access_level is none or organization.")
	default:
		return nil, internalError(nil)
	}
	out, err := actionsAccess(ctx, repo)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "repo:" + repo.String()
	st.detail = map[string]any{"access_level": string(out.AccessLevel), "agents": *out.Agents}
	return api.SetActionsAccess200JSONResponse(out), nil
}

// auditCrossRead records a job token's read of a repo other than its own
// (actions.repo.read), by via (api or lfs), outside the request's
// transaction, which for a read is read-only. A read that can't be
// recorded is refused.
func (s *Server) auditCrossRead(ctx context.Context, r *http.Request, cred *Credential, repo uuid.UUID, via, operation string) error {
	if cred == nil || !cred.Job || slices.Contains(cred.Repos, repo.String()) {
		return nil
	}
	id, err := uuid.Parse(cred.ID)
	if err != nil {
		return internalError(err)
	}
	if _, err := s.store.Queries().ActionsCrossRead(context.WithoutCancel(ctx), db.ActionsCrossReadParams{Credential: id, Repo: repo,
		Via: via, Operation: operation, SourceIp: sourceIP(r), UserAgent: r.UserAgent(), At: s.now()}); err != nil {
		slog.ErrorContext(ctx, "actions: auditing a job token's read of another repo", "err", err)
		return problem(http.StatusServiceUnavailable, "unavailable", "Hagane can't record this read now.")
	}
	return nil
}
