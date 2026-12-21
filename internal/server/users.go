package server

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
)

func (s *Server) GetAuthenticatedUser(ctx context.Context, _ api.GetAuthenticatedUserRequestObject) (api.GetAuthenticatedUserResponseObject, error) {
	p := principalFrom(ctx) // authorize has made sure there is one
	row, err := q(ctx).CurrentPrincipal(ctx, uuid.MustParse(p.ID))
	if store.NotFound(err) {
		return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetAuthenticatedUser200JSONResponse(api.AuthenticatedUser{Login: row.Login, DisplayName: row.DisplayName,
		Kind: api.AuthenticatedUserKind(row.Kind), Enterprise: row.Enterprise, OnBehalfOf: row.OnBehalfOf,
		AvatarUrl: userAvatarURL(ctx, row.Login, row.AvatarHash)}), nil
}

// GetUser: RLS keeps principals to the caller's enterprise, so someone
// not signed in, or from another enterprise, sees none.
func (s *Server) GetUser(ctx context.Context, req api.GetUserRequestObject) (api.GetUserResponseObject, error) {
	if strings.HasPrefix(strings.ToLower(req.Login), "deleted-") { // a purged principal's tombstone
		return nil, notFound()
	}
	row, err := q(ctx).GetProfile(ctx, req.Login)
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetUser200JSONResponse(api.UserProfile{Login: row.Login, DisplayName: row.DisplayName, Kind: api.UserProfileKind(row.Kind),
		OnBehalfOf: row.OnBehalfOf, CreatedAt: row.CreatedAt, AvatarUrl: userAvatarURL(ctx, row.Login, row.AvatarHash)}), nil
}

func (s *Server) ListIdentityProviders(ctx context.Context, _ api.ListIdentityProvidersRequestObject) (api.ListIdentityProvidersResponseObject, error) {
	rows, err := q(ctx).SignInProviders(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.IdentityProviderList{Items: make([]api.IdentityProvider, 0, len(rows))}
	for _, r := range rows {
		out.Items = append(out.Items, api.IdentityProvider{Slug: r.Slug, Name: r.DisplayName, Url: "/login/" + r.Slug})
	}
	return api.ListIdentityProviders200JSONResponse(out), nil
}

// repoPermissions keeps the repo-level ones (the effective set can carry
// others, such as an org role's), sorted.
func repoPermissions(perms []string) []string {
	out := []string{}
	for _, p := range perms {
		if specmeta.Permissions[p] == "repo" {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func (s *Server) GetOrganization(ctx context.Context, req api.GetOrganizationRequestObject) (api.GetOrganizationResponseObject, error) {
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	o, err := q(ctx).GetOrg(ctx, a.OrgID)
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	perms := []string{}
	for _, p := range viewerPermissions(ctx) {
		if specmeta.Permissions[p] == "org" {
			perms = append(perms, p)
		}
	}
	slices.Sort(perms)
	hash, err := q(ctx).OrgAvatarHash(ctx, o.ID)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetOrganization200JSONResponse{Id: o.ID, Login: o.Login, Name: o.Name, CreatedAt: o.CreatedAt, ViewerPermissions: perms,
		AvatarUrl: orgAvatarURL(ctx, o.Login, hash)}, nil
}
