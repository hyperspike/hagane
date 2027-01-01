package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Hagane as an OAuth 2.0 authorization server and OpenID Connect
// provider, for the enterprise's and orgs' apps (oauth_apps.go; docs/
// guides/oauth-apps.md): Argo CD signs people in through it, and
// Woodpecker is meant to.
//
//   - GET /login/oauth/authorize (RFC 6749 §4.1, PKCE S256 of RFC 7636):
//     the signed-in person's browser, sent by the app. An app that isn't
//     trusted, and that the person hasn't let in with these scopes, goes
//     to the consent page (/oauth/authorize/{id} in the SPA) first.
//   - POST /login/oauth/token, /login/oauth/access_token (Gitea's name)
//     and /oauth/token: grant_type authorization_code and refresh_token,
//     beside hags' and workloads' grants (OAuthToken).
//   - GET or POST /login/oauth/userinfo: the person's claims.
//
// ID tokens are signed by Hagane's own issuer (iss is Hagane's URL, with
// discovery at /.well-known/openid-configuration), with aud the client_id
// and typ IDTokenType. Client ids are UUIDs Hagane makes, and the
// audiences of Hagane's own tokens (gitdb, hagane-lfs, hagane-registry,
// distribution) aren't, so an ID token is never for one of them; nor
// does its typ pass issuer.Verify.

// The OAuth apps' endpoints.
const (
	OAuthAuthorizePath   = "/login/oauth/authorize"
	OAuthLoginTokenPath  = "/login/oauth/token"        // #nosec G101 -- a URL path, not a credential
	OAuthAccessTokenPath = "/login/oauth/access_token" // #nosec G101 -- a URL path, not a credential
	OAuthUserinfoPath    = "/login/oauth/userinfo"
)

const (
	oauthCodeLife    = time.Minute
	oauthRequestLife = 10 * time.Minute
	oauthAccessLife  = time.Hour
	oauthRefreshLife = 30 * 24 * time.Hour
	oauthMaxLife     = userTokenMax
	oauthIDTokenLife = time.Hour
	authCodeGrant    = "authorization_code"
)

// oidcScopes are OpenID Connect's: what the app learns of the person.
// They grant nothing in the API.
var oidcScopes = []string{"openid", "profile", "email", "groups"}

var (
	pkceChallenge = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	pkceVerifier  = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
)

// oauthIssuer is iss: the issuer's URL, which is Hagane's.
func (s *Server) oauthIssuer() string {
	if s.issuer != nil {
		return s.issuer.URL()
	}
	return s.baseURL
}

// OIDCDiscovery is what Hagane's issuer's discovery document says of its
// OpenID provider, at base (Hagane's URL, the issuer's).
func OIDCDiscovery(base string) map[string]any {
	base = strings.TrimRight(base, "/")
	return map[string]any{
		"authorization_endpoint":                         base + OAuthAuthorizePath,
		"token_endpoint":                                 base + OAuthLoginTokenPath,
		"userinfo_endpoint":                              base + OAuthUserinfoPath,
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{authCodeGrant, "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"client_secret_basic", "client_secret_post", "none"},
		"scopes_supported":                               scopeNames(),
		"claims_supported":                               []string{"sub", "iss", "aud", "exp", "iat", "auth_time", "nonce", "preferred_username", "name", "email", "email_verified", "groups"},
		"authorization_response_iss_parameter_supported": true,
		"request_parameter_supported":                    false,
		"request_uri_parameter_supported":                false,
		"claims_parameter_supported":                     false,
	}
}

// oauthScopes parses a scope parameter: known scopes, each once, sorted.
func oauthScopes(param string) ([]string, string) {
	var out []string
	for _, sc := range strings.Fields(param) {
		if _, ok := specmeta.Scopes[sc]; !ok {
			return nil, "There is no scope " + sc + "."
		}
		if !slices.Contains(out, sc) {
			out = append(out, sc)
		}
	}
	if len(out) == 0 {
		return nil, "Name the scopes the app needs, such as openid profile email groups."
	}
	slices.Sort(out)
	return out, ""
}

// scopePerms is what scopes let a token do in the API; OpenID Connect's
// let it do nothing (an empty list, never nil, which would be all).
func scopePerms(scopes []string) []string {
	perms := []string{}
	for _, sc := range scopes {
		for _, p := range specmeta.Scopes[sc] {
			if !slices.Contains(perms, p) {
				perms = append(perms, p)
			}
		}
	}
	slices.Sort(perms)
	return perms
}

func randomCode() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// withParams is u with params added to its query (those with a value).
func withParams(u string, kv ...string) string {
	p, err := url.Parse(u)
	if err != nil {
		return u
	}
	q := p.Query()
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			q.Set(kv[i], kv[i+1])
		}
	}
	p.RawQuery = q.Encode()
	return p.String()
}

// oauthErrorURL is an error sent back to the app (RFC 6749 §4.1.2.1).
func (s *Server) oauthErrorURL(redirect, state, code, desc string) string {
	return withParams(redirect, "error", code, "error_description", desc, "state", state, "iss", s.oauthIssuer())
}

type oauthCodeArgs struct {
	app                     uuid.UUID
	redirect                string
	scopes, perms           []string
	state, nonce, challenge string
}

// oauthCodeRedirect makes a code for the signed-in person, who has let
// the app in, and is where it sends the browser.
func (s *Server) oauthCodeRedirect(ctx context.Context, a oauthCodeArgs) (string, error) {
	code, err := randomCode()
	if err != nil {
		return "", internalError(err)
	}
	now := s.now()
	ok, err := q(ctx).OAuthCode(ctx, db.OAuthCodeParams{CodeHash: hashSecret(code), AppID: a.app, RedirectUri: a.redirect,
		Scopes: a.scopes, Permissions: a.perms, Nonce: a.nonce, CodeChallenge: a.challenge, At: now, ExpiresAt: now.Add(oauthCodeLife)})
	if err != nil {
		return "", internalError(err)
	}
	if !ok {
		return "", problem(http.StatusForbidden, "forbidden", "Only your own signed-in session signs you in to an app you let in.")
	}
	return withParams(a.redirect, "code", code, "state", a.state, "iss", s.oauthIssuer()), nil
}

// oauthPage answers the browser with a short page, for what can't be sent
// back to the app: an unknown client or redirect address (RFC 6749
// §4.1.2.1 forbids redirecting then).
func oauthPage(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><title>Can't sign you in</title><h1>Can't sign you in to this app</h1><p>" +
		html.EscapeString(msg) + "</p><p><a href=\"/\">Go to Hagane</a></p>\n"))
}

// authorizeAnswer is what /login/oauth/authorize does: send the browser
// somewhere (to) or show a page (status, msg).
type authorizeAnswer struct {
	to     string
	status int
	msg    string
}

func seeOther(to string) authorizeAnswer { return authorizeAnswer{to: to} }
func authPage(status int, msg string) authorizeAnswer {
	return authorizeAnswer{status: status, msg: msg}
}

// OAuthAuthorize is GET (or POST) /login/oauth/authorize: the person's
// browser, sent by an app to sign them in.
func (s *Server) OAuthAuthorize() http.Handler {
	return s.sessionAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, POST")
			oauthPage(w, http.StatusMethodNotAllowed, "Open this address in a browser.")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			oauthPage(w, http.StatusBadRequest, "The request can't be read.")
			return
		}
		if !s.writable() {
			oauthPage(w, http.StatusServiceUnavailable, "Hagane is in maintenance: try again in a while.")
			return
		}
		var out authorizeAnswer
		err := s.callerTx(r, principalFrom(r.Context()), credentialFrom(r.Context()), func(ctx context.Context, _ *db.Queries) error {
			var err error
			out, err = s.oauthAuthorize(ctx, r)
			return err
		})
		if err != nil {
			slog.Error("oauth: authorizing", "err", err)
			oauthPage(w, http.StatusInternalServerError, "Something went wrong: try again.")
			return
		}
		if out.to == "" {
			oauthPage(w, out.status, out.msg)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, out.to, http.StatusSeeOther)
	}))
}

func (s *Server) oauthAuthorize(ctx context.Context, r *http.Request) (authorizeAnswer, error) {
	f := r.Form
	for _, k := range []string{"client_id", "redirect_uri", "response_type", "scope", "state", "nonce", "code_challenge",
		"code_challenge_method", "prompt", "response_mode"} {
		if len(f[k]) > 1 {
			return authPage(http.StatusBadRequest, "The request names "+k+" more than once."), nil
		}
	}
	cid, err := uuid.Parse(f.Get("client_id"))
	if err != nil || cid.String() != f.Get("client_id") {
		return authPage(http.StatusBadRequest, "The app that sent you here isn't one Hagane knows (its client_id is wrong)."), nil
	}
	rows, err := q(ctx).OAuthClient(ctx, db.OAuthClientParams{ClientID: cid})
	if err != nil {
		return authorizeAnswer{}, err
	}
	p, c := principalFrom(ctx), credentialFrom(ctx)
	if len(rows) == 0 || p != nil && p.Enterprise != rows[0].EnterpriseID.String() {
		return authPage(http.StatusBadRequest, "The app that sent you here isn't one Hagane knows (its client_id is wrong)."), nil
	}
	app := rows[0]
	// Always named, and named again at the token endpoint (OpenID Connect
	// Core §3.1.2.1 asks for it): matched exactly, with no default.
	redirect := f.Get("redirect_uri")
	if !slices.Contains(app.RedirectUris, redirect) {
		return authPage(http.StatusBadRequest, "The app asked to send you back to an address it didn't register, so Hagane won't: "+
			"its owners must add it to the app's redirect addresses."), nil
	}
	state := f.Get("state")
	if len(state) > 1024 {
		return authPage(http.StatusBadRequest, "The app's state is too long."), nil
	}
	fail := func(code, desc string) (authorizeAnswer, error) {
		return seeOther(s.oauthErrorURL(redirect, state, code, desc)), nil
	}
	if f.Get("response_type") != "code" {
		return fail("unsupported_response_type", "Only response_type code is served.")
	}
	if m := f.Get("response_mode"); m != "" && m != "query" {
		return fail("invalid_request", "Only response_mode query is served.")
	}
	scopes, why := oauthScopes(f.Get("scope"))
	if why != "" {
		return fail("invalid_scope", why)
	}
	challenge, method := f.Get("code_challenge"), f.Get("code_challenge_method")
	switch {
	case challenge == "" && method != "":
		return fail("invalid_request", "code_challenge_method without a code_challenge.")
	case challenge != "" && method != "S256":
		return fail("invalid_request", "Only code_challenge_method S256 is served.")
	case challenge != "" && !pkceChallenge.MatchString(challenge):
		return fail("invalid_request", "code_challenge isn't an S256 challenge.")
	case challenge == "" && !app.Confidential:
		return fail("invalid_request", "A public app must use PKCE (code_challenge with S256).")
	}
	nonce := f.Get("nonce")
	if len(nonce) > 512 {
		return fail("invalid_request", "The nonce is too long.")
	}
	prompts := strings.Fields(f.Get("prompt"))
	for _, pr := range prompts {
		if !slices.Contains([]string{"none", "consent", "login", "select_account"}, pr) {
			return fail("invalid_request", "prompt "+pr+" isn't one of none, consent, login and select_account.")
		}
	}
	silent := slices.Contains(prompts, "none")
	if silent && len(prompts) > 1 {
		return fail("invalid_request", "prompt none goes alone.")
	}

	// Signed in, in a browser, as a person: not a bot or agent (which have
	// no sessions), nor an admin impersonating one.
	if p == nil || c == nil || c.Kind != "session" {
		if silent {
			return fail("login_required", "Sign in to Hagane first.")
		}
		return seeOther("/login?return_to=" + url.QueryEscape(OAuthAuthorizePath+"?"+f.Encode())), nil
	}
	if p.Kind != "user" || p.Impersonation != nil {
		return fail("access_denied", "Only a person signs in to an app, as themselves.")
	}
	if p.Frozen != "" {
		return fail("access_denied", "Your account is frozen.")
	}
	if refused, err := q(ctx).EnterpriseIPRefused(ctx); err != nil {
		return authorizeAnswer{}, err
	} else if refused {
		return fail("access_denied", "Your address isn't on the enterprise's IP allowlist.")
	}
	// An org's app: the org's single sign-on and IP allowlist, as for its
	// repositories.
	if app.OrgID != uuid.Nil {
		unmet, err := q(ctx).OAuthSSOUnmet(ctx, app.OrgID)
		if err != nil {
			return authorizeAnswer{}, err
		}
		switch {
		case unmet == "":
		case !strings.HasPrefix(unmet, "!") && !silent:
			return seeOther("/login?provider=" + url.QueryEscape(unmet) + "&return_to=" + url.QueryEscape(OAuthAuthorizePath+"?"+f.Encode())), nil
		case unmet == "!ip":
			return fail("access_denied", unmetIP)
		case strings.HasPrefix(unmet, "!"):
			return fail("access_denied", "The organization's policy keeps you from this app.")
		default:
			return fail("login_required", unmetSSO)
		}
	}
	perms := scopePerms(scopes)
	if err := meetsTokenPolicy(ctx, home{eid: app.EnterpriseID, oid: app.OrgID}, "user", oauthAccessLife, perms); err != nil {
		return fail("access_denied", "A token policy refuses this app's scopes: "+errDetail(err))
	}
	granted, err := q(ctx).OAuthGranted(ctx, db.OAuthGrantedParams{AppID: app.ID, Scopes: scopes})
	if err != nil {
		return authorizeAnswer{}, err
	}
	if !app.Trusted && (!granted || slices.Contains(prompts, "consent")) {
		if silent {
			return fail("consent_required", "Let the app in on Hagane first.")
		}
		now := s.now()
		id, err := q(ctx).OAuthRequestStart(ctx, db.OAuthRequestStartParams{AppID: app.ID, RedirectUri: redirect, Scopes: scopes,
			Permissions: perms, State: state, Nonce: nonce, CodeChallenge: challenge, At: now, ExpiresAt: now.Add(oauthRequestLife)})
		if err != nil {
			return authorizeAnswer{}, err
		}
		if id == uuid.Nil {
			return fail("access_denied", "Only your own signed-in session signs you in to an app.")
		}
		return seeOther("/oauth/authorize/" + id.String()), nil
	}
	if app.Trusted && !granted {
		ok, err := q(ctx).OAuthGrant(ctx, db.OAuthGrantParams{AppID: app.ID, Scopes: scopes, At: s.now()})
		if err != nil {
			return authorizeAnswer{}, err
		}
		if !ok {
			return fail("access_denied", "Only your own signed-in session signs you in to an app.")
		}
		if err := s.record(ctx, AuditRecord{Event: "oauth.grant.approved", Operation: "authorizeOAuthApp",
			Resource: "oauth_app:" + app.ID.String(), Detail: map[string]any{"client_id": app.ID.String(), "name": app.Name,
				"scopes": scopes, "trusted": true}}, ""); err != nil {
			return authorizeAnswer{}, err
		}
	}
	to, err := s.oauthCodeRedirect(ctx, oauthCodeArgs{app: app.ID, redirect: redirect, scopes: scopes, perms: perms, state: state,
		nonce: nonce, challenge: challenge})
	if p, ok := err.(*Problem); ok {
		return fail("access_denied", p.Detail)
	}
	if err != nil {
		return authorizeAnswer{}, err
	}
	return seeOther(to), nil
}

func errDetail(err error) string {
	if p, ok := err.(*Problem); ok {
		return p.Detail
	}
	return "try again."
}

// --- the token endpoint ---

// oauthClient authenticates the app at the token endpoint (RFC 6749
// §2.3.1): a confidential one by its secret, with Basic or in the form; a
// public one by client_id alone (its code's PKCE verifier is checked). It
// answers and returns false when it doesn't.
func (s *Server) oauthClient(ctx context.Context, w http.ResponseWriter, r *http.Request) (db.OAuthClientRow, bool) {
	form := r.PostForm
	id, secret, basic := r.BasicAuth()
	if basic {
		var e1, e2 error
		id, e1 = url.QueryUnescape(id)
		secret, e2 = url.QueryUnescape(secret)
		if e1 != nil || e2 != nil || form.Get("client_secret") != "" || form.Get("client_id") != "" && form.Get("client_id") != id {
			oauthError(w, http.StatusBadRequest, "invalid_request", "Authenticate the client one way: Basic or the form.")
			return db.OAuthClientRow{}, false
		}
	} else {
		id, secret = form.Get("client_id"), form.Get("client_secret")
	}
	refuse := func() (db.OAuthClientRow, bool) {
		if basic {
			w.Header().Set("WWW-Authenticate", `Basic realm="hagane"`)
		}
		oauthError(w, http.StatusUnauthorized, "invalid_client", "The client isn't one Hagane knows, or its secret is wrong.")
		return db.OAuthClientRow{}, false
	}
	cid, err := uuid.Parse(id)
	if err != nil || cid.String() != id {
		return refuse()
	}
	arg := db.OAuthClientParams{ClientID: cid}
	if secret != "" {
		arg.SecretHash = hashSecret(secret)
	}
	rows, err := q(ctx).OAuthClient(ctx, arg)
	if err != nil {
		slog.Error("oauth: a client", "err", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "Try again.")
		return db.OAuthClientRow{}, false
	}
	if len(rows) == 0 {
		return refuse()
	}
	app := rows[0]
	if app.Confidential && !app.SecretOk || !app.Confidential && secret != "" {
		return refuse()
	}
	return app, true
}

// oauthAppToken answers grant_type authorization_code and, for an app,
// refresh_token.
func (s *Server) oauthAppToken(w http.ResponseWriter, r *http.Request, grant string) {
	form := r.PostForm
	access, err1 := newTokenSecret("user")
	refresh, err2 := newTokenSecret("refresh")
	if err1 != nil || err2 != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "Try again.")
		return
	}
	var answered bool
	var app db.OAuthClientRow
	var row db.OAuthExchangeRow
	now := s.now()
	err := s.callerTx(r, nil, nil, func(ctx context.Context, qs *db.Queries) error {
		var ok bool
		if app, ok = s.oauthClient(ctx, w, r); !ok {
			answered = true
			return nil
		}
		if grant == authCodeGrant {
			code := form.Get("code")
			if code == "" {
				answered = true
				oauthError(w, http.StatusBadRequest, "invalid_request", "code is required.")
				return nil
			}
			challenge := ""
			if v := form.Get("code_verifier"); v != "" {
				if !pkceVerifier.MatchString(v) {
					answered = true
					oauthError(w, http.StatusBadRequest, "invalid_request", "code_verifier isn't a PKCE verifier.")
					return nil
				}
				sum := sha256.Sum256([]byte(v))
				challenge = base64.RawURLEncoding.EncodeToString(sum[:])
			} else if !app.Confidential {
				answered = true
				oauthError(w, http.StatusBadRequest, "invalid_request", "A public app sends its code_verifier.")
				return nil
			}
			var err error
			row, err = qs.OAuthExchange(ctx, db.OAuthExchangeParams{CodeHash: hashSecret(code), AppID: app.ID, RedirectUri: form.Get("redirect_uri"),
				CodeChallenge: challenge, AccessHash: hashSecret(access), RefreshHash: hashSecret(refresh),
				AccessExpires: now.Add(oauthAccessLife), RefreshLife: interval(oauthRefreshLife), MaxLife: interval(oauthMaxLife), At: now})
			return err
		}
		old := form.Get("refresh_token")
		if old == "" {
			answered = true
			oauthError(w, http.StatusBadRequest, "invalid_request", "refresh_token is required.")
			return nil
		}
		rr, err := qs.OAuthRefresh(ctx, db.OAuthRefreshParams{RefreshTokenHash: hashSecret(old), AppID: app.ID, AccessHash: hashSecret(access),
			RefreshHash: hashSecret(refresh), AccessExpires: now.Add(oauthAccessLife), RefreshLife: interval(oauthRefreshLife),
			MaxLife: interval(oauthMaxLife), At: now})
		row = db.OAuthExchangeRow{Problem: rr.Problem, TokenID: rr.TokenID, PrincipalID: rr.PrincipalID, CredentialID: rr.CredentialID,
			Scopes: rr.Scopes, AuthTime: rr.AuthTime, Login: rr.Login, Name: rr.Name, Email: rr.Email, Groups: rr.Groups}
		return err
	})
	if answered {
		return
	}
	if err != nil {
		slog.Error("oauth: issuing a token", "grant", grant, "err", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "Try again.")
		return
	}
	switch row.Problem {
	case "":
	case "reused":
		if row.TokenID != uuid.Nil {
			slog.Warn("oauth: a code or refresh token was used twice; what it issued is revoked", "grant", grant, "client_id", app.ID,
				"principal", row.PrincipalID, "tokens", row.TokenID)
		}
		oauthError(w, http.StatusBadRequest, "invalid_grant", "That "+grantNoun(grant)+" was used already, so what it issued is revoked: sign in again.")
		return
	case "expired":
		oauthError(w, http.StatusBadRequest, "invalid_grant", "That "+grantNoun(grant)+" expired: sign in again.")
		return
	case "frozen":
		oauthError(w, http.StatusBadRequest, "invalid_grant", "This token is frozen by a security finding.")
		return
	default:
		oauthError(w, http.StatusBadRequest, "invalid_grant", "That "+grantNoun(grant)+" doesn't work here: sign in again.")
		return
	}
	out := map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(oauthAccessLife / time.Second),
		"refresh_token": refresh, "scope": strings.Join(row.Scopes, " ")}
	if slices.Contains(row.Scopes, "openid") {
		idt, err := s.idToken(r.Context(), app.ID, row)
		if err != nil {
			slog.Error("oauth: signing an ID token", "err", err)
			oauthError(w, http.StatusInternalServerError, "server_error", "Try again.")
			return
		}
		out["id_token"] = idt
	}
	writeOAuth(w, out)
}

func grantNoun(grant string) string {
	if grant == authCodeGrant {
		return "code"
	}
	return "refresh token"
}

// oidcClaims are the person's claims the scopes let the app have.
func oidcClaims(scopes []string, login, name, email string, groups []string) map[string]any {
	c := map[string]any{}
	if slices.Contains(scopes, "profile") {
		c["preferred_username"], c["name"] = login, name
		if name == "" {
			c["name"] = login
		}
	}
	if slices.Contains(scopes, "email") && email != "" {
		// From the person's identity provider (a verified claim, or SCIM):
		// Hagane keeps no address of its own.
		c["email"], c["email_verified"] = email, true
	}
	if slices.Contains(scopes, "groups") {
		c["groups"] = nonNilStrings(groups)
	}
	return c
}

func (s *Server) idToken(ctx context.Context, client uuid.UUID, row db.OAuthExchangeRow) (string, error) {
	if s.issuer == nil {
		return "", errNoIssuer
	}
	claims := oidcClaims(row.Scopes, row.Login, row.Name, row.Email, row.Groups)
	claims["auth_time"] = row.AuthTime.Unix()
	if row.Nonce != "" {
		claims["nonce"] = row.Nonce
	}
	tok, _, err := s.issuer.Sign(ctx, issuer.Token{Subject: row.PrincipalID.String(), Audience: client.String(), TTL: oauthIDTokenLife,
		Claims: claims, Type: issuer.IDTokenType})
	return tok, err
}

type noIssuer struct{}

func (noIssuer) Error() string { return "oauth: no issuer to sign ID tokens with" }

var errNoIssuer error = noIssuer{}

// --- userinfo ---

// OAuthUserinfo is GET or POST /login/oauth/userinfo (OpenID Connect
// Core §5.3): the claims of the person an app's access token is for.
func (s *Server) OAuthUserinfo() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		invalid := func(status int, code, desc string) {
			w.Header().Set("WWW-Authenticate", `Bearer error="`+code+`", error_description="`+desc+`"`)
			oauthError(w, status, code, desc)
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || tok == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="hagane"`)
			oauthError(w, http.StatusUnauthorized, "invalid_token", "Send the access token as a Bearer token.")
			return
		}
		p, c, err := s.lookup(r.Context(), tok)
		if err != nil {
			oauthError(w, http.StatusInternalServerError, "server_error", "Try again.")
			return
		}
		if p == nil || c.Kind != "token" {
			invalid(http.StatusUnauthorized, "invalid_token", "The access token isn't one Hagane issued to an app, or it expired.")
			return
		}
		var rows []db.OAuthUserinfoRow
		err = s.callerTx(r, p, c, func(ctx context.Context, qs *db.Queries) error {
			var err error
			rows, err = qs.OAuthUserinfo(ctx)
			return err
		})
		if err != nil {
			slog.Error("oauth: userinfo", "err", err)
			oauthError(w, http.StatusInternalServerError, "server_error", "Try again.")
			return
		}
		if len(rows) == 0 {
			invalid(http.StatusUnauthorized, "invalid_token", "The access token isn't one Hagane issued to an app, or it expired.")
			return
		}
		u := rows[0]
		if !slices.Contains(u.Scopes, "openid") {
			invalid(http.StatusForbidden, "insufficient_scope", "The app wasn't granted openid.")
			return
		}
		out := oidcClaims(u.Scopes, u.Login, u.Name, u.Email, u.Groups)
		out["sub"] = u.PrincipalID.String()
		writeOAuth(w, out)
	})
}
