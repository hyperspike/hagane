package server

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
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
		Kind: api.AuthenticatedUserKind(row.Kind), Enterprise: row.Enterprise, OnBehalfOf: row.OnBehalfOf}), nil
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
