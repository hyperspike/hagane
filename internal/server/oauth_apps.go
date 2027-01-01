package server

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// OAuth apps (docs/design/tool-compat.md §5, docs/guides/oauth-apps.md):
// the enterprise's and orgs' apps, which sign people in through Hagane
// (oauth.go) and act as them. Their owners manage them here; RLS keeps
// each to those who hold enterprise.oauthapps.* or org.oauthapps.*.

// oauthOwner is whose apps a request is about: the enterprise's own
// (oid nil) or an org's.
type oauthOwner struct {
	eid uuid.UUID
	oid *uuid.UUID
	org string
}

func enterpriseApps(ctx context.Context, slug string) (oauthOwner, error) {
	h, err := enterpriseHome(ctx, slug)
	return oauthOwner{eid: h.eid}, err
}

func orgApps(ctx context.Context, login string) (oauthOwner, error) {
	h, err := orgHome(ctx, login)
	if err != nil {
		return oauthOwner{}, err
	}
	return oauthOwner{oid: &h.oid, org: login}, nil
}

// validRedirect says what is wrong with u as a redirect address, or "":
// https, or http on a loopback host (RFC 8252 §7.3), absolute, with no
// fragment, no user and no wildcard. They are matched exactly.
func validRedirect(u string) string {
	p, err := url.Parse(u)
	switch {
	case err != nil || !p.IsAbs() || p.Host == "" || p.Opaque != "":
		return "isn't an absolute URL"
	case strings.Contains(u, "#"):
		return "has a fragment"
	case p.User != nil:
		return "has a user name"
	case strings.Contains(u, "*"):
		return "has a wildcard; addresses are matched exactly"
	case p.Scheme == "https":
		return ""
	case p.Scheme == "http":
		if h := p.Hostname(); h == "localhost" || h == "127.0.0.1" || h == "::1" {
			return ""
		} else if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
			return "is http on a loopback address other than 127.0.0.1 or [::1]"
		}
		return "is http on a host that isn't loopback (127.0.0.1, [::1] or localhost): use https"
	}
	return "isn't https"
}

func checkRedirects(uris []string) error {
	for i, u := range uris {
		if why := validRedirect(u); why != "" {
			return tokenField("redirect_uris", "The redirect address "+u+" "+why+".")
		}
		if slices.Contains(uris[:i], u) {
			return tokenField("redirect_uris", "The redirect address "+u+" is listed twice.")
		}
	}
	return nil
}

func oauthAppAPI(id uuid.UUID, org, name string, uris []string, conf, trusted bool, secretAt *time.Time, created, updated time.Time) api.OAuthApp {
	a := api.OAuthApp{ClientId: id.String(), Org: org, Name: name, RedirectUris: nonNilStrings(uris), Confidential: conf, Trusted: trusted,
		CreatedAt: created, UpdatedAt: updated}
	if secretAt != nil {
		a.SecretCreatedAt = *secretAt
	}
	return a
}

// oauthClientID is a client_id as Hagane writes them, or 404.
func oauthClientID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil || id.String() != s {
		return uuid.Nil, notFound()
	}
	return id, nil
}

func (s *Server) listOAuthApps(ctx context.Context, o oauthOwner, cursor string, lim int) (api.OAuthAppPage, error) {
	if lim <= 0 {
		lim = 30
	}
	arg := db.ListOAuthAppsParams{OrgID: o.oid, Lim: int32(lim + 1)}
	if cursor != "" {
		key, err := decodeCursor(cursor)
		if err != nil {
			return api.OAuthAppPage{}, err
		}
		at, id, ok := strings.Cut(key, "|")
		t, terr := time.Parse(time.RFC3339Nano, at)
		u, uerr := uuid.Parse(id)
		if !ok || terr != nil || uerr != nil {
			return api.OAuthAppPage{}, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
		arg.AfterAt, arg.AfterID = &t, u
	}
	rows, err := q(ctx).ListOAuthApps(ctx, arg)
	if err != nil {
		return api.OAuthAppPage{}, internalError(err)
	}
	page := api.OAuthAppPage{Items: []api.OAuthApp{}}
	for i, r := range rows {
		if i == lim {
			last := rows[i-1]
			next := encodeCursor(last.CreatedAt.Format(time.RFC3339Nano) + "|" + last.ID.String())
			page.NextCursor = next
			break
		}
		page.Items = append(page.Items, oauthAppAPI(r.ID, r.OrgLogin, r.Name, r.RedirectUris, r.Confidential, r.Trusted, r.SecretCreatedAt,
			r.CreatedAt, r.UpdatedAt))
	}
	return page, nil
}

func (s *Server) getOAuthApp(ctx context.Context, o oauthOwner, clientID string) (api.OAuthApp, error) {
	id, err := oauthClientID(clientID)
	if err != nil {
		return api.OAuthApp{}, err
	}
	rows, err := q(ctx).ListOAuthApps(ctx, db.ListOAuthAppsParams{OrgID: o.oid, ID: &id, Lim: 1})
	if err != nil {
		return api.OAuthApp{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.OAuthApp{}, notFound()
	}
	r := rows[0]
	return oauthAppAPI(r.ID, r.OrgLogin, r.Name, r.RedirectUris, r.Confidential, r.Trusted, r.SecretCreatedAt, r.CreatedAt, r.UpdatedAt), nil
}

func (s *Server) createOAuthApp(ctx context.Context, o oauthOwner, b api.CreateOAuthApp) (api.OAuthAppCreated, error) {
	name := strings.TrimSpace(b.Name)
	if name == "" {
		return api.OAuthAppCreated{}, tokenField("name", "An app needs a name.")
	}
	if err := checkRedirects(b.RedirectUris); err != nil {
		return api.OAuthAppCreated{}, err
	}
	if b.Trusted && o.oid != nil {
		return api.OAuthAppCreated{}, tokenField("trusted", "Only the enterprise's own apps may be trusted; an org's always ask.")
	}
	confidential := b.Confidential == nil || *b.Confidential
	now := s.now()
	arg := db.CreateOAuthAppParams{EnterpriseID: o.eid, OrgID: o.oid, Name: name, RedirectUris: b.RedirectUris,
		Confidential: confidential, Trusted: b.Trusted, At: now}
	var secret string
	if confidential {
		var err error
		if secret, err = newTokenSecret("oauth"); err != nil {
			return api.OAuthAppCreated{}, err
		}
		arg.SecretHash, arg.SecretCreatedAt = hashSecret(secret), &now
	}
	r, err := q(ctx).CreateOAuthApp(ctx, arg)
	if nameTaken(err) {
		return api.OAuthAppCreated{}, appNameConflict(name)
	}
	if err != nil {
		return api.OAuthAppCreated{}, internalError(err)
	}
	a := oauthAppAPI(r.ID, o.org, r.Name, r.RedirectUris, r.Confidential, r.Trusted, r.SecretCreatedAt, r.CreatedAt, r.UpdatedAt)
	st := stateFrom(ctx)
	st.resource = "oauth_app:" + a.ClientId
	st.detail = map[string]any{"client_id": a.ClientId, "name": a.Name, "redirect_uris": a.RedirectUris, "confidential": a.Confidential,
		"trusted": a.Trusted}
	return api.OAuthAppCreated{ClientId: a.ClientId, ClientSecret: secret, Org: a.Org, Name: a.Name, RedirectUris: a.RedirectUris,
		Confidential: a.Confidential, Trusted: a.Trusted, SecretCreatedAt: a.SecretCreatedAt, CreatedAt: a.CreatedAt,
		UpdatedAt: a.UpdatedAt}, nil
}

func (s *Server) updateOAuthApp(ctx context.Context, o oauthOwner, clientID string, b api.UpdateOAuthApp) (api.OAuthApp, error) {
	id, err := oauthClientID(clientID)
	if err != nil {
		return api.OAuthApp{}, err
	}
	arg := db.UpdateOAuthAppParams{ID: id, OrgID: o.oid, Trusted: b.Trusted, At: s.now()}
	detail := map[string]any{"client_id": clientID}
	if b.Name != nil {
		n := strings.TrimSpace(*b.Name)
		if n == "" {
			return api.OAuthApp{}, tokenField("name", "An app needs a name.")
		}
		arg.Name, detail["name"] = &n, n
	}
	if b.RedirectUris != nil {
		if err := checkRedirects(*b.RedirectUris); err != nil {
			return api.OAuthApp{}, err
		}
		arg.RedirectUris, detail["redirect_uris"] = *b.RedirectUris, *b.RedirectUris
	}
	if b.Trusted != nil {
		if *b.Trusted && o.oid != nil {
			return api.OAuthApp{}, tokenField("trusted", "Only the enterprise's own apps may be trusted; an org's always ask.")
		}
		detail["trusted"] = *b.Trusted
	}
	r, err := q(ctx).UpdateOAuthApp(ctx, arg)
	if nameTaken(err) {
		return api.OAuthApp{}, appNameConflict(*arg.Name)
	}
	if store.NotFound(err) {
		return api.OAuthApp{}, notFound()
	}
	if err != nil {
		return api.OAuthApp{}, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "oauth_app:"+clientID, detail
	return oauthAppAPI(r.ID, o.org, r.Name, r.RedirectUris, r.Confidential, r.Trusted, r.SecretCreatedAt, r.CreatedAt, r.UpdatedAt), nil
}

func (s *Server) deleteOAuthApp(ctx context.Context, o oauthOwner, clientID string) error {
	a, err := s.getOAuthApp(ctx, o, clientID)
	if err != nil {
		return err
	}
	ok, err := q(ctx).DeleteOAuthApp(ctx, db.DeleteOAuthAppParams{ID: uuid.MustParse(a.ClientId), At: s.now()})
	if err != nil {
		return internalError(err)
	}
	if !ok {
		return notFound()
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "oauth_app:"+a.ClientId, map[string]any{"client_id": a.ClientId, "name": a.Name}
	return nil
}

func (s *Server) regenerateOAuthSecret(ctx context.Context, o oauthOwner, clientID string) (api.OAuthAppSecret, error) {
	a, err := s.getOAuthApp(ctx, o, clientID)
	if err != nil {
		return api.OAuthAppSecret{}, err
	}
	if !a.Confidential {
		return api.OAuthAppSecret{}, problem(http.StatusBadRequest, "public_app", "A public app has no client secret: it uses PKCE.")
	}
	secret, err := newTokenSecret("oauth")
	if err != nil {
		return api.OAuthAppSecret{}, err
	}
	r, err := q(ctx).SetOAuthAppSecret(ctx, db.SetOAuthAppSecretParams{ID: uuid.MustParse(a.ClientId), OrgID: o.oid,
		SecretHash: hashSecret(secret), At: s.now()})
	if store.NotFound(err) {
		return api.OAuthAppSecret{}, notFound()
	}
	if err != nil {
		return api.OAuthAppSecret{}, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "oauth_app:"+a.ClientId, map[string]any{"client_id": a.ClientId, "name": a.Name}
	out := api.OAuthAppSecret{ClientId: a.ClientId, ClientSecret: secret}
	if r.SecretCreatedAt != nil {
		out.SecretCreatedAt = *r.SecretCreatedAt
	}
	return out, nil
}

// --- the enterprise's ---

func (s *Server) ListEnterpriseOAuthApps(ctx context.Context, req api.ListEnterpriseOAuthAppsRequestObject) (api.ListEnterpriseOAuthAppsResponseObject, error) {
	o, err := enterpriseApps(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	page, err := s.listOAuthApps(ctx, o, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListEnterpriseOAuthApps200JSONResponse(page), nil
}

func (s *Server) CreateEnterpriseOAuthApp(ctx context.Context, req api.CreateEnterpriseOAuthAppRequestObject) (api.CreateEnterpriseOAuthAppResponseObject, error) {
	o, err := enterpriseApps(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	a, err := s.createOAuthApp(ctx, o, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateEnterpriseOAuthApp201JSONResponse(a), nil
}

func (s *Server) GetEnterpriseOAuthApp(ctx context.Context, req api.GetEnterpriseOAuthAppRequestObject) (api.GetEnterpriseOAuthAppResponseObject, error) {
	o, err := enterpriseApps(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	a, err := s.getOAuthApp(ctx, o, req.ClientId)
	if err != nil {
		return nil, err
	}
	return api.GetEnterpriseOAuthApp200JSONResponse(a), nil
}

func (s *Server) UpdateEnterpriseOAuthApp(ctx context.Context, req api.UpdateEnterpriseOAuthAppRequestObject) (api.UpdateEnterpriseOAuthAppResponseObject, error) {
	o, err := enterpriseApps(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	a, err := s.updateOAuthApp(ctx, o, req.ClientId, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateEnterpriseOAuthApp200JSONResponse(a), nil
}

func (s *Server) DeleteEnterpriseOAuthApp(ctx context.Context, req api.DeleteEnterpriseOAuthAppRequestObject) (api.DeleteEnterpriseOAuthAppResponseObject, error) {
	o, err := enterpriseApps(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	if err := s.deleteOAuthApp(ctx, o, req.ClientId); err != nil {
		return nil, err
	}
	return api.DeleteEnterpriseOAuthApp204Response{}, nil
}

func (s *Server) RegenerateEnterpriseOAuthAppSecret(ctx context.Context, req api.RegenerateEnterpriseOAuthAppSecretRequestObject) (api.RegenerateEnterpriseOAuthAppSecretResponseObject, error) {
	o, err := enterpriseApps(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	sec, err := s.regenerateOAuthSecret(ctx, o, req.ClientId)
	if err != nil {
		return nil, err
	}
	return api.RegenerateEnterpriseOAuthAppSecret200JSONResponse(sec), nil
}

// --- an org's ---

func (s *Server) ListOrgOAuthApps(ctx context.Context, req api.ListOrgOAuthAppsRequestObject) (api.ListOrgOAuthAppsResponseObject, error) {
	o, err := orgApps(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	page, err := s.listOAuthApps(ctx, o, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListOrgOAuthApps200JSONResponse(page), nil
}

func (s *Server) CreateOrgOAuthApp(ctx context.Context, req api.CreateOrgOAuthAppRequestObject) (api.CreateOrgOAuthAppResponseObject, error) {
	o, err := orgApps(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	a, err := s.createOAuthApp(ctx, o, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateOrgOAuthApp201JSONResponse(a), nil
}

func (s *Server) GetOrgOAuthApp(ctx context.Context, req api.GetOrgOAuthAppRequestObject) (api.GetOrgOAuthAppResponseObject, error) {
	o, err := orgApps(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	a, err := s.getOAuthApp(ctx, o, req.ClientId)
	if err != nil {
		return nil, err
	}
	return api.GetOrgOAuthApp200JSONResponse(a), nil
}

func (s *Server) UpdateOrgOAuthApp(ctx context.Context, req api.UpdateOrgOAuthAppRequestObject) (api.UpdateOrgOAuthAppResponseObject, error) {
	o, err := orgApps(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	a, err := s.updateOAuthApp(ctx, o, req.ClientId, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateOrgOAuthApp200JSONResponse(a), nil
}

func (s *Server) DeleteOrgOAuthApp(ctx context.Context, req api.DeleteOrgOAuthAppRequestObject) (api.DeleteOrgOAuthAppResponseObject, error) {
	o, err := orgApps(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.deleteOAuthApp(ctx, o, req.ClientId); err != nil {
		return nil, err
	}
	return api.DeleteOrgOAuthApp204Response{}, nil
}

func (s *Server) RegenerateOrgOAuthAppSecret(ctx context.Context, req api.RegenerateOrgOAuthAppSecretRequestObject) (api.RegenerateOrgOAuthAppSecretResponseObject, error) {
	o, err := orgApps(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	sec, err := s.regenerateOAuthSecret(ctx, o, req.ClientId)
	if err != nil {
		return nil, err
	}
	return api.RegenerateOrgOAuthAppSecret200JSONResponse(sec), nil
}

// --- the person's side: consent and grants ---

func (s *Server) oauthRequest(ctx context.Context, id uuid.UUID) (db.OAuthRequestRow, error) {
	if _, err := userHome(ctx); err != nil {
		return db.OAuthRequestRow{}, err
	}
	rows, err := q(ctx).OAuthRequest(ctx, db.OAuthRequestParams{ID: id, At: s.now()})
	if err != nil {
		return db.OAuthRequestRow{}, internalError(err)
	}
	if len(rows) == 0 {
		return db.OAuthRequestRow{}, problem(http.StatusNotFound, "not_found",
			"No app is waiting on you with that request. Requests last 10 minutes, and only the browser that started one sees it: sign in to the app again.")
	}
	return rows[0], nil
}

func (s *Server) GetOAuthAuthorization(ctx context.Context, req api.GetOAuthAuthorizationRequestObject) (api.GetOAuthAuthorizationResponseObject, error) {
	r, err := s.oauthRequest(ctx, req.AuthorizationId)
	if err != nil {
		return nil, err
	}
	return api.GetOAuthAuthorization200JSONResponse{Id: r.ID, ClientId: r.AppID.String(), Name: r.Name,
		Owner: api.OAuthAppOwner{Kind: api.OAuthAppOwnerKind(r.OwnerKind), Login: r.OwnerLogin}, RedirectUri: r.RedirectUri,
		Scopes: nonNilStrings(r.Scopes), ExpiresAt: r.ExpiresAt}, nil
}

func (s *Server) ApproveOAuthAuthorization(ctx context.Context, req api.ApproveOAuthAuthorizationRequestObject) (api.ApproveOAuthAuthorizationResponseObject, error) {
	r, err := s.oauthRequest(ctx, req.AuthorizationId)
	if err != nil {
		return nil, err
	}
	h, _ := userHome(ctx)
	if err := meetsTokenPolicy(ctx, h, "user", oauthAccessLife, r.Permissions); err != nil {
		return nil, err
	}
	ok, err := q(ctx).OAuthGrant(ctx, db.OAuthGrantParams{AppID: r.AppID, Scopes: r.Scopes, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusForbidden, "forbidden", "Only your own signed-in session lets an app in.")
	}
	to, err := s.oauthCodeRedirect(ctx, oauthCodeArgs{app: r.AppID, redirect: r.RedirectUri, scopes: r.Scopes, perms: r.Permissions,
		state: r.State, nonce: r.Nonce, challenge: r.CodeChallenge})
	if err != nil {
		return nil, err
	}
	if _, err := q(ctx).OAuthRequestEnd(ctx, r.ID); err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "oauth_app:" + r.AppID.String()
	st.detail = map[string]any{"client_id": r.AppID.String(), "name": r.Name, "scopes": r.Scopes}
	return api.ApproveOAuthAuthorization200JSONResponse{RedirectTo: to}, nil
}

func (s *Server) DenyOAuthAuthorization(ctx context.Context, req api.DenyOAuthAuthorizationRequestObject) (api.DenyOAuthAuthorizationResponseObject, error) {
	r, err := s.oauthRequest(ctx, req.AuthorizationId)
	if err != nil {
		return nil, err
	}
	if _, err := q(ctx).OAuthRequestEnd(ctx, r.ID); err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "oauth_app:" + r.AppID.String()
	st.detail = map[string]any{"client_id": r.AppID.String(), "name": r.Name, "scopes": r.Scopes}
	return api.DenyOAuthAuthorization200JSONResponse{RedirectTo: s.oauthErrorURL(r.RedirectUri, r.State, "access_denied",
		"The person turned the app away.")}, nil
}

func (s *Server) ListUserOAuthGrants(ctx context.Context, _ api.ListUserOAuthGrantsRequestObject) (api.ListUserOAuthGrantsResponseObject, error) {
	if _, err := userHome(ctx); err != nil {
		return nil, err
	}
	rows, err := q(ctx).MyOAuthGrants(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.OAuthGrantList{Items: []api.OAuthGrant{}}
	epoch := time.Unix(0, 0)
	for _, r := range rows {
		g := api.OAuthGrant{ClientId: r.ClientID.String(), Name: r.Name, Owner: api.OAuthAppOwner{Kind: api.OAuthAppOwnerKind(r.OwnerKind),
			Login: r.OwnerLogin}, Scopes: nonNilStrings(r.Scopes), GrantedAt: r.GrantedAt}
		if !r.LastUsedAt.Equal(epoch) {
			g.LastUsedAt = r.LastUsedAt.Truncate(time.Minute)
		}
		out.Items = append(out.Items, g)
	}
	return api.ListUserOAuthGrants200JSONResponse(out), nil
}

func (s *Server) RevokeUserOAuthGrant(ctx context.Context, req api.RevokeUserOAuthGrantRequestObject) (api.RevokeUserOAuthGrantResponseObject, error) {
	if _, err := userHome(ctx); err != nil {
		return nil, err
	}
	id, err := oauthClientID(req.ClientId)
	if err != nil {
		return nil, err
	}
	ok, err := q(ctx).RevokeOAuthGrant(ctx, db.RevokeOAuthGrantParams{AppID: id, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusNotFound, "not_found", "You haven't let that app in.")
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "oauth_app:"+id.String(), map[string]any{"client_id": id.String()}
	return api.RevokeUserOAuthGrant204Response{}, nil
}

func nameTaken(err error) bool {
	return store.IsUniqueViolation(err, "oauth_apps_enterprise_name") || store.IsUniqueViolation(err, "oauth_apps_org_name")
}

func appNameConflict(name string) *Problem {
	return problem(http.StatusConflict, "conflict", "There is an app named "+name+" already: an app's name is its owner's only one.")
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
