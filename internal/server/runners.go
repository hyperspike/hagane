package server

import (
	"context"
	"strconv"
	"time"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Actions runners (S4 A1): registration tokens, and the runners they made,
// at repo and org scope.

const (
	runnerTokenTTL    = time.Hour
	runnerTokenMaxTTL = 7 * 24 * time.Hour
	// runnerOnline is how recently a runner must have asked for work to be
	// idle rather than offline; they poll every few seconds.
	runnerOnline = time.Minute
)

func (s *Server) runnerAt(ctx context.Context, org string) (layer, error) {
	if org == "" {
		return s.repoLayer(ctx), nil
	}
	return orgLayer(ctx, org)
}

func (s *Server) createRunnerToken(ctx context.Context, l layer, body *api.CreateRunnerToken) (api.RunnerToken, error) {
	class := api.RunnerStandard
	ttl := runnerTokenTTL
	if body != nil {
		if body.Class != "" {
			class = body.Class
		}
		if body.ExpiresIn != 0 {
			ttl = time.Duration(body.ExpiresIn) * time.Second
		}
	}
	if !class.Valid() {
		return api.RunnerToken{}, invalid("class", "standard or agent")
	}
	if ttl < time.Minute || ttl > runnerTokenMaxTTL {
		return api.RunnerToken{}, invalid("expires_in", "from 60 seconds to a week")
	}
	tok, hash := actions.NewRegistrationToken()
	now := s.now()
	exp := now.Add(ttl)
	p := db.CreateRunnerTokenParams{Class: string(class), Hash: hash, Now: now, Expires: exp}
	if l.rid != nil {
		p.Repo = l.rid
	} else {
		p.Org = l.oid
	}
	id, err := q(ctx).CreateRunnerToken(ctx, p)
	switch {
	case store.IsCode(err, "42501"):
		return api.RunnerToken{}, notFound()
	case err != nil:
		return api.RunnerToken{}, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "runner_token:" + id.String()
	st.detail = map[string]any{"token_id": id, "class": class, "scope": l.level, "expires_at": exp}
	return api.RunnerToken{Token: tok, Class: class, ExpiresAt: exp}, nil
}

func (s *Server) runnerAPI(r db.ListRepoRunnersRow) api.Runner {
	out := api.Runner{Id: r.ID, Name: r.Name, Class: api.RunnerClass(r.Class), Labels: r.Labels, Version: r.Version,
		Ephemeral: r.Ephemeral, CreatedAt: r.CreatedAt, Scope: api.RunnerScopeEnterprise, Status: api.RunnerOffline}
	switch {
	case r.RepoID != nil:
		out.Scope = api.RunnerScopeRepo
	case r.OrgID != nil:
		out.Scope = api.RunnerScopeOrg
	}
	if r.LastSeenAt != nil {
		out.LastSeenAt = *r.LastSeenAt
		if s.now().Sub(*r.LastSeenAt) < runnerOnline {
			out.Status = api.RunnerIdle
		}
	}
	if r.Busy && out.Status == api.RunnerIdle {
		out.Status = api.RunnerActive
	}
	if out.Labels == nil {
		out.Labels = []string{}
	}
	return out
}

func (s *Server) listRunners(ctx context.Context, l layer, cursor api.CursorParam, limit api.LimitParam) (api.RunnerPage, error) {
	c, err := cursorOr(cursor)
	if err != nil {
		return api.RunnerPage{}, err
	}
	var after int64
	if c != "" {
		if after, err = strconv.ParseInt(c, 10, 64); err != nil {
			return api.RunnerPage{}, invalid("cursor", "not a cursor this list gave")
		}
	}
	n := limitOr(limit)
	var rows []db.ListRepoRunnersRow
	if l.rid != nil {
		rows, err = q(ctx).ListRepoRunners(ctx, db.ListRepoRunnersParams{Repo: *l.rid, After: after, Lim: int32(n + 1)})
	} else {
		var org []db.ListOrgRunnersRow
		org, err = q(ctx).ListOrgRunners(ctx, db.ListOrgRunnersParams{Org: *l.oid, After: after, Lim: int32(n + 1)})
		for _, r := range org {
			rows = append(rows, db.ListRepoRunnersRow(r))
		}
	}
	if err != nil {
		return api.RunnerPage{}, internalError(err)
	}
	page := api.RunnerPage{Items: []api.Runner{}}
	for i, r := range rows {
		if i == n {
			page.NextCursor = encodeCursor(strconv.FormatInt(rows[i-1].ID, 10))
			break
		}
		page.Items = append(page.Items, s.runnerAPI(r))
	}
	return page, nil
}

func (s *Server) deleteRunner(ctx context.Context, l layer, id int64) error {
	p := db.DeleteRunnerParams{Runner: id, Now: s.now()}
	if l.rid != nil {
		p.Repo = l.rid
	} else {
		p.Org = l.oid
	}
	ok, err := q(ctx).DeleteRunner(ctx, p)
	if err != nil {
		return internalError(err)
	}
	if !ok {
		return notFound()
	}
	st := stateFrom(ctx)
	st.resource = "runner:" + strconv.FormatInt(id, 10)
	st.detail = map[string]any{"runner_id": id, "scope": l.level}
	return nil
}

func (s *Server) ListRepoRunners(ctx context.Context, req api.ListRepoRunnersRequestObject) (api.ListRepoRunnersResponseObject, error) {
	p, err := s.listRunners(ctx, s.repoLayer(ctx), req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListRepoRunners200JSONResponse(p), nil
}

func (s *Server) ListOrgRunners(ctx context.Context, req api.ListOrgRunnersRequestObject) (api.ListOrgRunnersResponseObject, error) {
	l, err := s.runnerAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	p, err := s.listRunners(ctx, l, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListOrgRunners200JSONResponse(p), nil
}

func (s *Server) CreateRepoRunnerToken(ctx context.Context, req api.CreateRepoRunnerTokenRequestObject) (api.CreateRepoRunnerTokenResponseObject, error) {
	t, err := s.createRunnerToken(ctx, s.repoLayer(ctx), req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateRepoRunnerToken201JSONResponse(t), nil
}

func (s *Server) CreateOrgRunnerToken(ctx context.Context, req api.CreateOrgRunnerTokenRequestObject) (api.CreateOrgRunnerTokenResponseObject, error) {
	l, err := s.runnerAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	t, err := s.createRunnerToken(ctx, l, req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateOrgRunnerToken201JSONResponse(t), nil
}

func (s *Server) DeleteRepoRunner(ctx context.Context, req api.DeleteRepoRunnerRequestObject) (api.DeleteRepoRunnerResponseObject, error) {
	if err := s.deleteRunner(ctx, s.repoLayer(ctx), req.RunnerId); err != nil {
		return nil, err
	}
	return api.DeleteRepoRunner204Response{}, nil
}

func (s *Server) DeleteOrgRunner(ctx context.Context, req api.DeleteOrgRunnerRequestObject) (api.DeleteOrgRunnerResponseObject, error) {
	l, err := s.runnerAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.deleteRunner(ctx, l, req.RunnerId); err != nil {
		return nil, err
	}
	return api.DeleteOrgRunner204Response{}, nil
}
