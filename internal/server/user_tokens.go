package server

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Users' own API tokens (00097): the bearer tokens scripts and other tools
// use as them. One does what its user may, or less when it's narrowed, and
// always expires. Only a signed-in session mints one (x-surface: ui, and
// hagane_mint_user_token checks), so a leaked token can't outlive itself.

const (
	userTokenDefault = 30 * 24 * time.Hour
	userTokenMax     = 366 * 24 * time.Hour
)

// userHome names repositories as owner/name, across the enterprise.
func userHome(ctx context.Context) (home, error) {
	p := principalFrom(ctx)
	if p.Kind != "user" {
		return home{}, problem(http.StatusForbidden, "forbidden", "Only users have personal tokens.")
	}
	return home{eid: uuid.MustParse(p.Enterprise)}, nil
}

func (s *Server) ListUserTokens(ctx context.Context, _ api.ListUserTokensRequestObject) (api.ListUserTokensResponseObject, error) {
	h, err := userHome(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).UserTokens(ctx, uuid.MustParse(principalFrom(ctx).ID))
	if err != nil {
		return nil, internalError(err)
	}
	approvals, err := q(ctx).MyTokenApprovals(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	byToken := map[uuid.UUID][]api.TokenApprovalRef{}
	for _, a := range approvals {
		byToken[a.CredentialID] = append(byToken[a.CredentialID], api.TokenApprovalRef{Id: a.ID, Org: a.OrgLogin,
			State: api.TokenApprovalRefState(a.State), Reason: a.Reason})
	}
	page := api.WorkloadTokenPage{Items: []api.WorkloadToken{}}
	for _, r := range rows {
		t := api.WorkloadToken{Id: r.ID, Name: r.Name, Permissions: r.Permissions, CreatedAt: r.CreatedAt,
			ExpiresAt: r.ExpiresAt, Revoked: r.Revoked, Approvals: byToken[r.ID]}
		if !r.LastUsedAt.Equal(time.Unix(0, 0)) {
			t.LastUsedAt = r.LastUsedAt
		}
		if t.Repositories, err = repoNames(ctx, h, r.RepoIds); err != nil {
			return nil, err
		}
		page.Items = append(page.Items, t)
	}
	return api.ListUserTokens200JSONResponse(page), nil
}

func (s *Server) CreateUserToken(ctx context.Context, req api.CreateUserTokenRequestObject) (api.CreateUserTokenResponseObject, error) {
	h, err := userHome(ctx)
	if err != nil {
		return nil, err
	}
	life := userTokenDefault
	if req.Body.ExpiresIn != 0 {
		life = time.Duration(req.Body.ExpiresIn) * time.Second
	}
	if life > userTokenMax {
		return nil, tokenField("expires_in", "A personal token lives at most 366 days.")
	}
	perms, repos, err := narrowToken(ctx, h, req.Body.Scopes, req.Body.Repositories)
	if err != nil {
		return nil, err
	}
	if err := meetsTokenPolicy(ctx, h, "user", life, perms); err != nil {
		return nil, err
	}
	secret, err := newTokenSecret("user")
	if err != nil {
		return nil, err
	}
	now := s.now()
	expires := now.Add(life)
	id, err := q(ctx).MintUserToken(ctx, db.MintUserTokenParams{SecretHash: hashSecret(secret), Name: req.Body.Name,
		Permissions: perms, RepoIds: repos, ExpiresAt: expires, At: now})
	if err != nil {
		return nil, internalError(err)
	}
	if id == nilID {
		return nil, problem(http.StatusForbidden, "forbidden", "Only a signed-in session creates personal tokens.")
	}
	// Orgs it names that require approval are asked for it now.
	for _, org := range req.Body.Orgs {
		res, err := q(ctx).RequestTokenApprovalNamed(ctx, db.RequestTokenApprovalNamedParams{Credential: id, OrgLogin: org, At: now})
		if err != nil {
			return nil, internalError(err)
		}
		if res == "unknown" {
			return nil, tokenField("orgs", "No org of your enterprise is called "+org+".")
		}
	}
	names, err := repoNames(ctx, h, repos)
	if err != nil {
		return nil, err
	}
	p := principalFrom(ctx)
	st := stateFrom(ctx)
	st.resource = "principal:" + p.ID
	st.detail = map[string]any{"token_id": id.String(), "name": req.Body.Name, "expires_at": expires, "permissions": perms, "repositories": names}
	return api.CreateUserToken201JSONResponse{Id: id, Name: req.Body.Name, Token: secret, Permissions: perms,
		Repositories: names, ExpiresAt: expires}, nil
}

func (s *Server) RevokeUserToken(ctx context.Context, req api.RevokeUserTokenRequestObject) (api.RevokeUserTokenResponseObject, error) {
	if _, err := userHome(ctx); err != nil {
		return nil, err
	}
	var ok bool
	var err error
	if inWindow(ctx) {
		ok, err = s.windowRevokeUserToken(ctx, req.TokenId)
	} else {
		ok, err = q(ctx).RevokeUserToken(ctx, db.RevokeUserTokenParams{TokenID: req.TokenId, At: s.now()})
	}
	if p, isP := err.(*Problem); isP {
		return nil, p
	}
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusNotFound, "not_found", "You have no live token with that id.")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	st.detail = map[string]any{"token_id": req.TokenId.String()}
	return api.RevokeUserToken204Response{}, nil
}

// windowRevokeUserToken is RevokeUserToken through the maintenance window.
func (s *Server) windowRevokeUserToken(ctx context.Context, id uuid.UUID) (bool, error) {
	p := principalFrom(ctx)
	if p == nil || p.Kind != "user" {
		return false, nil
	}
	rows, err := q(ctx).UserTokens(ctx, uuid.MustParse(p.ID))
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if r.ID == id && !r.Revoked && !s.denied(ctx, id) {
			return true, s.windowRevoke(ctx, id)
		}
	}
	return false, nil
}
