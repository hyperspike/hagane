package server

import (
	"context"
	"net/http"
	"time"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/ssf"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// An identity provider's Shared Signals receiver (internal/ssf,
// docs/design/step-up-ssf-dbsc.md §2): what its pushes must be.

func (s *Server) ssfReceiver(ctx context.Context, slug string) (api.SSFReceiver, error) {
	r, err := q(ctx).GetSSFReceiver(ctx, slug)
	if store.NotFound(err) {
		return api.SSFReceiver{}, notFound()
	}
	if err != nil {
		return api.SSFReceiver{}, internalError(err)
	}
	out := api.SSFReceiver{Issuer: r.Issuer, JwksUri: r.JwksUri, Audience: r.Audience, RevokeTokens: r.RevokeTokens, PushUrl: ssf.PushURL(s.baseURL, slug),
		DeliveryMethod: ssf.DeliveryPush, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	if !r.LastEventAt.Equal(time.Unix(0, 0)) {
		out.LastEventAt = r.LastEventAt
	}
	if !r.LastVerifiedAt.Equal(time.Unix(0, 0)) {
		out.LastVerifiedAt = r.LastVerifiedAt
	}
	return out, nil
}

func (s *Server) GetIdentityProviderSsf(ctx context.Context, req api.GetIdentityProviderSsfRequestObject) (api.GetIdentityProviderSsfResponseObject, error) {
	out, err := s.ssfReceiver(ctx, req.Idp)
	if err != nil {
		return nil, err
	}
	return api.GetIdentityProviderSsf200JSONResponse(out), nil
}

func (s *Server) SetIdentityProviderSsf(ctx context.Context, req api.SetIdentityProviderSsfRequestObject) (api.SetIdentityProviderSsfResponseObject, error) {
	b := req.Body
	aud := ssf.PushURL(s.baseURL, req.Idp)
	if b.Audience != "" {
		aud = b.Audience
	}
	jwks := b.JwksUri
	revoke := b.RevokeTokens == nil || *b.RevokeTokens
	ok, err := q(ctx).SetSSFReceiver(ctx, db.SetSSFReceiverParams{Slug: req.Idp, Issuer: b.Issuer, JwksUri: jwks, Audience: aud,
		RevokeTokens: revoke, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, notFound()
	}
	st := stateFrom(ctx)
	st.resource = "idp:" + req.Idp
	st.detail = map[string]any{"issuer": b.Issuer, "jwks_uri": jwks, "audience": aud, "revoke_tokens": revoke}
	out, err := s.ssfReceiver(ctx, req.Idp)
	if err != nil {
		return nil, err
	}
	return api.SetIdentityProviderSsf200JSONResponse(out), nil
}

func (s *Server) DeleteIdentityProviderSsf(ctx context.Context, req api.DeleteIdentityProviderSsfRequestObject) (api.DeleteIdentityProviderSsfResponseObject, error) {
	if _, err := s.ssfReceiver(ctx, req.Idp); err != nil {
		return nil, err
	}
	ok, err := q(ctx).DeleteSSFReceiver(ctx, req.Idp)
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusForbidden, "forbidden", "You need enterprise.idps.write.")
	}
	stateFrom(ctx).resource = "idp:" + req.Idp
	return api.DeleteIdentityProviderSsf204Response{}, nil
}
