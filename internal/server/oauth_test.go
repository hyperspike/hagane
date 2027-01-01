package server_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"golang.org/x/oauth2"

	client "github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// oauthHarness is a harness that is an OpenID provider too: op serves
// discovery, the JWKS and the OAuth endpoints, at the issuer's URL.
type oauthHarness struct {
	*harness
	op   *httptest.Server
	is   *issuer.Issuer
	now  func() time.Time
	tick func(time.Duration)
}

func newOAuthHarness(t *testing.T) *oauthHarness {
	t.Helper()
	var at atomic.Int64
	at.Store(fixture.Now.UnixNano())
	now := func() time.Time { return time.Unix(0, at.Load()).UTC() }
	git := server.NewFakeGit(fixture.Now, fixture.Branches, fixture.RepoWidgets, fixture.RepoSite, fixture.RepoHandbook)
	s := servertest.NewWith(t, git, now)
	s.Git = git
	ts := httptest.NewServer(checkPerms(t, s.DB, newConformance(t).wrap(server.New(s.Server))))
	t.Cleanup(ts.Close)
	mux := http.NewServeMux()
	op := httptest.NewServer(mux)
	t.Cleanup(op.Close)
	is := issuer.New(s.DB.App, issuer.Options{URL: op.URL, Now: now, Discovery: server.OIDCDiscovery(op.URL)})
	if err := is.Init(ctx); err != nil {
		t.Fatal(err)
	}
	is.Register(mux)
	s.SetIssuer(is)
	for _, p := range []string{server.OAuthTokenPath, server.OAuthLoginTokenPath, server.OAuthAccessTokenPath} {
		mux.Handle(p, s.OAuthToken())
	}
	mux.Handle(server.OAuthAuthorizePath, s.OAuthAuthorize())
	mux.Handle(server.OAuthUserinfoPath, s.OAuthUserinfo())
	return &oauthHarness{harness: &harness{t: t, srv: s, ts: ts}, op: op, is: is, now: now,
		tick: func(d time.Duration) { at.Add(int64(d)) }}
}

const argoCallback = "https://argocd.example/auth/callback"

// app makes an enterprise app as Alice.
func (h *oauthHarness) app(body client.CreateOAuthApp) *client.OAuthAppCreated {
	h.t.Helper()
	r, err := h.as(fixture.TokenAlice).CreateEnterpriseOAuthAppWithResponse(ctx, "acme", body)
	want(h.t, "an app", r, err, 201)
	return r.JSON201
}

// browse is the browser at the authorization endpoint, as session ("" for
// none): where it is sent, or the page's status.
func (h *oauthHarness) browse(session, u string) (int, *url.URL) {
	h.t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	if session != "" {
		req.AddCookie(&http.Cookie{Name: "__Host-session", Value: session})
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		return res.StatusCode, nil
	}
	to, err := res.Location()
	if err != nil {
		h.t.Fatal(err)
	}
	return res.StatusCode, to
}

// authorizeURL is the authorization request for app, with params over
// the usual ones.
func (h *oauthHarness) authorizeURL(cid string, params map[string]string) string {
	q := url.Values{"response_type": {"code"}, "client_id": {cid}, "redirect_uri": {argoCallback},
		"scope": {"openid profile email groups"}, "state": {"st-1"}}
	for k, v := range params {
		if v == "" {
			q.Del(k)
		} else {
			q.Set(k, v)
		}
	}
	return h.op.URL + server.OAuthAuthorizePath + "?" + q.Encode()
}

// consent approves the waiting request the browser was sent to, as
// session, and is the app's callback with its code.
func (h *oauthHarness) consent(session string, to *url.URL) *url.URL {
	h.t.Helper()
	id, ok := strings.CutPrefix(to.Path, "/oauth/authorize/")
	if !ok {
		h.t.Fatalf("not the consent page: %v", to)
	}
	a, err := h.ui(session).ApproveOAuthAuthorizationWithResponse(ctx, uuid.MustParse(id))
	want(h.t, "approve", a, err, 200)
	back, err := url.Parse(a.JSON200.RedirectTo)
	if err != nil {
		h.t.Fatal(err)
	}
	return back
}

type appTokens struct {
	status  int
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	IDToken string `json:"id_token"`
	Type    string `json:"token_type"`
	Expiry  int    `json:"expires_in"`
	Scope   string `json:"scope"`
	Error   string `json:"error"`
}

// exchange posts form to the token endpoint at path, with Basic
// credentials when user isn't "".
func (h *oauthHarness) exchange(path string, form url.Values, user, pass string) appTokens {
	h.t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.op.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if user != "" {
		req.SetBasicAuth(url.QueryEscape(user), url.QueryEscape(pass))
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	var out appTokens
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		h.t.Fatalf("token endpoint: %d: %v", res.StatusCode, err)
	}
	out.status = res.StatusCode
	return out
}

// userinfo is /login/oauth/userinfo with access.
func (h *oauthHarness) userinfo(access string) (int, map[string]any) {
	h.t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.op.URL+server.OAuthUserinfoPath, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+access)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// TestOAuthOIDCFlow is Argo CD's sign-in, by go-oidc and x/oauth2 as a
// relying party uses them: discovery, the authorization code flow with
// PKCE and a nonce, the ID token checked against the JWKS, and userinfo.
func TestOAuthOIDCFlow(t *testing.T) {
	t.Parallel()
	h := newOAuthHarness(t)
	alice := h.as(fixture.TokenAlice)
	tm, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "admin"})
	want(t, "a team", tm, err, 201)
	am, err := alice.AddTeamMemberWithResponse(ctx, "acme", "admin", "alice", client.SetTeamMember{})
	want(t, "alice in it", am, err, 204)
	app := h.app(client.CreateOAuthApp{Name: "Argo CD", RedirectUris: []string{argoCallback}})
	if !app.Confidential || app.Trusted || !strings.HasPrefix(sec(app), "hgoauth_") || uuid.MustParse(app.ClientId).String() != app.ClientId {
		t.Fatalf("the app: %+v", app)
	}

	rp := oidc.ClientContext(ctx, h.op.Client())
	provider, err := oidc.NewProvider(rp, h.op.URL)
	if err != nil {
		t.Fatal(err)
	}
	var disc map[string]any
	if err := provider.Claims(&disc); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"issuer": h.op.URL, "jwks_uri": h.op.URL + "/.well-known/jwks.json",
		"authorization_endpoint": h.op.URL + server.OAuthAuthorizePath, "token_endpoint": h.op.URL + server.OAuthLoginTokenPath,
		"userinfo_endpoint": h.op.URL + server.OAuthUserinfoPath} {
		if disc[k] != v {
			t.Errorf("discovery: %s is %v", k, disc[k])
		}
	}
	if b, _ := json.Marshal(disc["code_challenge_methods_supported"]); string(b) != `["S256"]` {
		t.Errorf("discovery: code challenge methods %s", b)
	}
	if b, _ := json.Marshal(disc["response_types_supported"]); string(b) != `["code"]` {
		t.Errorf("discovery: response types %s", b)
	}
	cfg := oauth2.Config{ClientID: app.ClientId, ClientSecret: sec(app), Endpoint: provider.Endpoint(), RedirectURL: argoCallback,
		Scopes: []string{oidc.ScopeOpenID, "profile", "email", "groups"}}
	verifier := oauth2.GenerateVerifier()
	authURL := cfg.AuthCodeURL("st-1", oidc.Nonce("n-0S6_WzA2Mj"), oauth2.S256ChallengeOption(verifier))

	// Not signed in: to sign in, and back.
	st, to := h.browse("", authURL)
	if st != 303 || to.Path != "/login" || !strings.HasPrefix(to.Query().Get("return_to"), server.OAuthAuthorizePath+"?") {
		t.Fatalf("signed out: %d %v", st, to)
	}
	// Signed in: the app isn't trusted, so the consent page first, which
	// only Alice's session sees.
	st, to = h.browse(fixture.SessionAlice, authURL)
	if st != 303 || !strings.HasPrefix(to.Path, "/oauth/authorize/") {
		t.Fatalf("signed in: %d %v", st, to)
	}
	rid := uuid.MustParse(strings.TrimPrefix(to.Path, "/oauth/authorize/"))
	g, err := h.ui(fixture.SessionAlice).GetOAuthAuthorizationWithResponse(ctx, rid)
	want(t, "the consent page", g, err, 200)
	if g.JSON200.Name != "Argo CD" || g.JSON200.Owner.Kind != "enterprise" || g.JSON200.Owner.Login != "acme" ||
		g.JSON200.RedirectUri != argoCallback || strings.Join(g.JSON200.Scopes, " ") != "email groups openid profile" {
		t.Fatalf("the request: %+v", g.JSON200)
	}
	gb, err := h.ui(fixture.SessionBob).GetOAuthAuthorizationWithResponse(ctx, rid)
	want(t, "another person's request", gb, err, 404)
	gt, err := alice.GetOAuthAuthorizationWithResponse(ctx, rid)
	want(t, "a token sees a request", gt, err, 404)
	back := h.consent(fixture.SessionAlice, to)
	if back.Host != "argocd.example" || back.Query().Get("state") != "st-1" || back.Query().Get("iss") != h.op.URL || back.Query().Get("code") == "" {
		t.Fatalf("the callback: %v", back)
	}
	if rec := h.srv.Last(t); rec.Event != "oauth.grant.approved" {
		t.Fatalf("audit: %+v", rec)
	}

	tok, err := cfg.Exchange(rp, back.Query().Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		t.Fatal(err)
	}
	if tok.TokenType != "Bearer" || !strings.HasPrefix(tok.AccessToken, "hguser_") || !strings.HasPrefix(tok.RefreshToken, "hgrefresh_") ||
		tok.ExpiresIn != 3600 || tok.Extra("scope") != "email groups openid profile" {
		t.Fatalf("the token: %+v", tok)
	}
	raw, _ := tok.Extra("id_token").(string)
	idt, err := provider.Verifier(&oidc.Config{ClientID: app.ClientId, Now: h.now}).Verify(rp, raw)
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		Nonce    string   `json:"nonce"`
		Login    string   `json:"preferred_username"`
		Name     string   `json:"name"`
		Groups   []string `json:"groups"`
		AuthTime int64    `json:"auth_time"`
	}
	if err := idt.Claims(&claims); err != nil {
		t.Fatal(err)
	}
	if idt.Subject != fixture.Alice || idt.Issuer != h.op.URL || claims.Nonce != "n-0S6_WzA2Mj" || claims.Login != "alice" ||
		claims.Name == "" || claims.AuthTime == 0 || !slices.Contains(claims.Groups, "acme") || !slices.Contains(claims.Groups, "acme:admin") {
		t.Fatalf("the ID token: %+v %+v", idt, claims)
	}
	// Its own typ, for nobody but the app: not gitdb, nor Hagane.
	if _, err := h.is.Verify(ctx, raw, app.ClientId, nil); err == nil {
		t.Fatal("an ID token passed the issuer's Verify")
	}
	if _, err := h.is.Verify(ctx, raw, server.GitdbAudience, nil); err == nil {
		t.Fatal("an ID token passed for gitdb")
	}
	if st, _ := h.token(raw, "GET", "/user", nil); st != 401 {
		t.Fatalf("an ID token calls the API: %d", st)
	}

	info, err := provider.UserInfo(rp, oauth2.StaticTokenSource(tok))
	if err != nil {
		t.Fatal(err)
	}
	var ic struct {
		Login  string   `json:"preferred_username"`
		Groups []string `json:"groups"`
	}
	if err := info.Claims(&ic); err != nil {
		t.Fatal(err)
	}
	if info.Subject != fixture.Alice || ic.Login != "alice" || !slices.Equal(ic.Groups, claims.Groups) {
		t.Fatalf("userinfo: %+v %+v", info, ic)
	}
	if st, _ := h.userinfo(fixture.TokenAlice); st != 401 {
		t.Fatalf("userinfo with a personal token: %d", st)
	}
	if st, out := h.token(tok.AccessToken, "GET", "/user", nil); st == 200 {
		t.Fatalf("an OIDC-only token reads the user: %d %v", st, out)
	}
	// OpenID Connect's scopes grant nothing in the API.
	if st, out := h.token(tok.AccessToken, "GET", "/orgs/acme/repos", nil); st != 403 && st != 404 {
		t.Fatalf("an OIDC-only token lists repos: %d %v", st, out)
	}
	// Nor is it one of Alice's API tokens; it is one of her apps.
	ut, err := h.ui(fixture.SessionAlice).ListUserTokensWithResponse(ctx)
	want(t, "tokens", ut, err, 200)
	for _, x := range ut.JSON200.Items {
		if strings.HasPrefix(x.Name, "oauth:") {
			t.Fatalf("an app's token among the person's: %+v", x)
		}
	}
	gl, err := h.ui(fixture.SessionAlice).ListUserOAuthGrantsWithResponse(ctx)
	want(t, "grants", gl, err, 200)
	if len(gl.JSON200.Items) != 1 || gl.JSON200.Items[0].ClientId != app.ClientId || gl.JSON200.Items[0].Name != "Argo CD" {
		t.Fatalf("grants: %+v", gl.JSON200)
	}

	// Let in already: the next sign-in goes straight back, without asking.
	st, to = h.browse(fixture.SessionAlice, cfg.AuthCodeURL("st-2", oauth2.S256ChallengeOption(verifier)))
	if st != 303 || to.Host != "argocd.example" || to.Query().Get("code") == "" || to.Query().Get("state") != "st-2" {
		t.Fatalf("signed in again: %d %v", st, to)
	}
	// prompt=consent asks again; prompt=none with no session answers login_required.
	if st, to := h.browse(fixture.SessionAlice, cfg.AuthCodeURL("st", oauth2.SetAuthURLParam("prompt", "consent"))); st != 303 ||
		!strings.HasPrefix(to.Path, "/oauth/authorize/") {
		t.Fatalf("prompt=consent: %d %v", st, to)
	}
	if st, to := h.browse("", cfg.AuthCodeURL("st", oauth2.SetAuthURLParam("prompt", "none"))); st != 303 ||
		to.Query().Get("error") != "login_required" {
		t.Fatalf("prompt=none: %d %v", st, to)
	}

	// The token endpoint's other paths, with the secret in the form.
	st, to = h.browse(fixture.SessionAlice, h.authorizeURL(app.ClientId, nil))
	code := to.Query().Get("code")
	for _, p := range []string{server.OAuthAccessTokenPath, server.OAuthTokenPath} {
		r := h.exchange(p, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {argoCallback},
			"client_id": {app.ClientId}, "client_secret": {sec(app)}}, "", "")
		if p == server.OAuthAccessTokenPath && (r.status != 200 || r.IDToken == "") {
			t.Fatalf("%s: %+v", p, r)
		}
		if p == server.OAuthTokenPath && (r.status != 400 || r.Error != "invalid_grant") {
			t.Fatalf("a code used twice: %+v", r)
		}
	}

	// Turning the app away signs it out.
	rv, err := h.ui(fixture.SessionAlice).RevokeUserOAuthGrantWithResponse(ctx, app.ClientId)
	want(t, "turn it away", rv, err, 204)
	if rec := h.srv.Last(t); rec.Event != "oauth.grant.revoked" {
		t.Fatalf("audit: %+v", rec)
	}
	if st, _ := h.userinfo(tok.AccessToken); st != 401 {
		t.Fatalf("a revoked grant's token: %d", st)
	}
	if _, err := cfg.TokenSource(rp, &oauth2.Token{RefreshToken: tok.RefreshToken}).Token(); err == nil {
		t.Fatal("a revoked grant's refresh token works")
	}
	if st, to := h.browse(fixture.SessionAlice, h.authorizeURL(app.ClientId, nil)); st != 303 || !strings.HasPrefix(to.Path, "/oauth/authorize/") {
		t.Fatalf("turned away, then signing in: %d %v", st, to)
	}
}

// TestOAuthCodes: a code works once, for a minute, for its app, address
// and PKCE verifier; presented again, what it issued is revoked.
func TestOAuthCodes(t *testing.T) {
	t.Parallel()
	h := newOAuthHarness(t)
	app := h.app(client.CreateOAuthApp{Name: "Argo CD", RedirectUris: []string{argoCallback, "http://localhost:8085/auth/callback"},
		Trusted: ptr(true)})
	other := h.app(client.CreateOAuthApp{Name: "Other", RedirectUris: []string{argoCallback}, Trusted: ptr(true)})
	code := func(params map[string]string) string {
		t.Helper()
		st, to := h.browse(fixture.SessionAlice, h.authorizeURL(app.ClientId, params))
		if st != 303 || to.Query().Get("code") == "" {
			t.Fatalf("authorize: %d %v", st, to)
		}
		return to.Query().Get("code")
	}
	form := func(c string, kv ...string) url.Values {
		f := url.Values{"grant_type": {"authorization_code"}, "code": {c}, "redirect_uri": {argoCallback}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return f
	}
	// Trusted: no consent page, and the grant is recorded.
	c1 := code(nil)
	if rec := h.srv.Last(t); rec.Event != "oauth.grant.approved" || rec.Detail["trusted"] != true {
		t.Fatalf("audit: %+v", rec)
	}
	if r := h.exchange(server.OAuthLoginTokenPath, form(c1), other.ClientId, sec(other)); r.status != 400 || r.Error != "invalid_grant" {
		t.Fatalf("another app's code: %+v", r)
	}
	// Tried once, by anyone, it's spent.
	if r := h.exchange(server.OAuthLoginTokenPath, form(c1), app.ClientId, sec(app)); r.status != 400 || r.Error != "invalid_grant" {
		t.Fatalf("a code tried before: %+v", r)
	}
	if r := h.exchange(server.OAuthLoginTokenPath, form(code(nil), "redirect_uri", "http://localhost:8085/auth/callback"), app.ClientId,
		sec(app)); r.status != 400 || r.Error != "invalid_grant" {
		t.Fatalf("another address: %+v", r)
	}
	if r := h.exchange(server.OAuthLoginTokenPath, form(code(nil)), app.ClientId, "hgoauth_wrong"); r.status != 401 || r.Error != "invalid_client" {
		t.Fatalf("a wrong secret: %+v", r)
	}
	if r := h.exchange(server.OAuthLoginTokenPath, form(code(nil), "client_id", app.ClientId), "", ""); r.status != 401 || r.Error != "invalid_client" {
		t.Fatalf("a confidential app without its secret: %+v", r)
	}
	c2 := code(nil)
	h.tick(61 * time.Second)
	if r := h.exchange(server.OAuthLoginTokenPath, form(c2), app.ClientId, sec(app)); r.status != 400 || r.Error != "invalid_grant" {
		t.Fatalf("a code a minute old: %+v", r)
	}
	// PKCE, which a confidential app may use: a verifier must match, and
	// none given where a challenge was asked (or the reverse) is refused.
	v := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	c3 := code(map[string]string{"code_challenge": challengeOf(v), "code_challenge_method": "S256"})
	if r := h.exchange(server.OAuthLoginTokenPath, form(c3), app.ClientId, sec(app)); r.status != 400 || r.Error != "invalid_grant" {
		t.Fatalf("a challenge and no verifier: %+v", r)
	}
	if r := h.exchange(server.OAuthLoginTokenPath, form(code(nil), "code_verifier", v), app.ClientId, sec(app)); r.status != 400 || r.Error != "invalid_grant" {
		t.Fatalf("a verifier and no challenge: %+v", r)
	}
	c4 := code(map[string]string{"code_challenge": challengeOf(v), "code_challenge_method": "S256", "scope": "openid"})
	r := h.exchange(server.OAuthLoginTokenPath, form(c4, "code_verifier", v), app.ClientId, sec(app))
	if r.status != 200 || r.Access == "" || r.IDToken == "" || r.Scope != "openid" {
		t.Fatalf("a code with its verifier: %+v", r)
	}
	if st, out := h.userinfo(r.Access); st != 200 || out["sub"] != fixture.Alice || out["preferred_username"] != nil {
		t.Fatalf("userinfo, openid alone: %d %v", st, out)
	}
	// Presented again: the tokens it issued are revoked.
	if again := h.exchange(server.OAuthLoginTokenPath, form(c4, "code_verifier", v), app.ClientId, sec(app)); again.Error != "invalid_grant" {
		t.Fatalf("a code used twice: %+v", again)
	}
	if st, _ := h.userinfo(r.Access); st != 401 {
		t.Fatalf("a reused code's access token: %d", st)
	}
	if rr := h.exchange(server.OAuthLoginTokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {r.Refresh}}, app.ClientId,
		sec(app)); rr.Error != "invalid_grant" {
		t.Fatalf("a reused code's refresh token: %+v", rr)
	}

	// A new secret: the old one stops working.
	rs, err := h.as(fixture.TokenAlice).RegenerateEnterpriseOAuthAppSecretWithResponse(ctx, "acme", app.ClientId)
	want(t, "a new secret", rs, err, 200)
	if rs.JSON200.ClientSecret == sec(app) || h.srv.Last(t).Event != "oauth.app.secret.regenerated" {
		t.Fatalf("the new secret: %+v", rs.JSON200)
	}
	if r := h.exchange(server.OAuthLoginTokenPath, form(code(nil)), app.ClientId, sec(app)); r.Error != "invalid_client" {
		t.Fatalf("the old secret: %+v", r)
	}
	if r := h.exchange(server.OAuthLoginTokenPath, form(code(nil)), app.ClientId, rs.JSON200.ClientSecret); r.status != 200 {
		t.Fatalf("the new secret: %+v", r)
	}
}

// TestOAuthRefresh: refresh tokens rotate; one presented again revokes
// the chain.
func TestOAuthRefresh(t *testing.T) {
	t.Parallel()
	h := newOAuthHarness(t)
	app := h.app(client.CreateOAuthApp{Name: "Argo CD", RedirectUris: []string{argoCallback}, Trusted: ptr(true)})
	_, to := h.browse(fixture.SessionAlice, h.authorizeURL(app.ClientId, map[string]string{"scope": "openid repo:read"}))
	r0 := h.exchange(server.OAuthLoginTokenPath, url.Values{"grant_type": {"authorization_code"}, "code": {to.Query().Get("code")},
		"redirect_uri": {argoCallback}}, app.ClientId, sec(app))
	if r0.status != 200 || r0.Scope != "openid repo:read" {
		t.Fatalf("the first token: %+v", r0)
	}
	// repo:read lets it read Alice's repositories, as her.
	if st, _ := h.token(r0.Access, "GET", "/repos/acme/widgets", nil); st != 200 {
		t.Fatalf("a repo:read token reads a repo: %d", st)
	}
	if st, _ := h.token(r0.Access, "PATCH", "/repos/acme/widgets", map[string]any{"description": "x"}); st != 403 {
		t.Fatalf("a repo:read token writes a repo: %d", st)
	}
	refresh := func(rt string) appTokens {
		return h.exchange(server.OAuthLoginTokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}}, app.ClientId, sec(app))
	}
	r1 := refresh(r0.Refresh)
	if r1.status != 200 || r1.Refresh == r0.Refresh || r1.Access == r0.Access || r1.IDToken == "" || r1.Scope != "openid repo:read" {
		t.Fatalf("refreshed: %+v", r1)
	}
	if st, _ := h.userinfo(r1.Access); st != 200 {
		t.Fatalf("the new access token: %d", st)
	}
	// Only its own app refreshes it.
	other := h.app(client.CreateOAuthApp{Name: "Other", RedirectUris: []string{argoCallback}})
	if r := h.exchange(server.OAuthLoginTokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {r1.Refresh}}, other.ClientId,
		sec(other)); r.Error != "invalid_grant" {
		t.Fatalf("another app refreshes: %+v", r)
	}
	// The one it replaced, again: someone else had it, so the chain ends.
	if r := refresh(r0.Refresh); r.status != 400 || r.Error != "invalid_grant" {
		t.Fatalf("a replaced refresh token: %+v", r)
	}
	if r := refresh(r1.Refresh); r.Error != "invalid_grant" {
		t.Fatalf("the chain after a reuse: %+v", r)
	}
	if st, _ := h.userinfo(r1.Access); st != 401 {
		t.Fatalf("the access token after a reuse: %d", st)
	}
	// hags' refresh tokens aren't an app's, nor the reverse.
	if r := h.exchange(server.OAuthTokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {r1.Refresh}, "client_id": {"hags"}},
		"", ""); r.status == 200 {
		t.Fatalf("hags refreshes an app's token: %+v", r)
	}

	// Deleting the app signs everyone out of it.
	_, to = h.browse(fixture.SessionAlice, h.authorizeURL(app.ClientId, nil))
	r2 := h.exchange(server.OAuthLoginTokenPath, url.Values{"grant_type": {"authorization_code"}, "code": {to.Query().Get("code")},
		"redirect_uri": {argoCallback}}, app.ClientId, sec(app))
	d, err := h.as(fixture.TokenAlice).DeleteEnterpriseOAuthAppWithResponse(ctx, "acme", app.ClientId)
	want(t, "delete", d, err, 204)
	if h.srv.Last(t).Event != "oauth.app.deleted" {
		t.Fatalf("audit: %+v", h.srv.Last(t))
	}
	if st, _ := h.userinfo(r2.Access); st != 401 {
		t.Fatalf("a deleted app's token: %d", st)
	}
	if st, _ := h.browse(fixture.SessionAlice, h.authorizeURL(app.ClientId, nil)); st != 400 {
		t.Fatalf("a deleted app signs in: %d", st)
	}
}

// TestOAuthPublicApps: an app with no secret must use PKCE.
func TestOAuthPublicApps(t *testing.T) {
	t.Parallel()
	h := newOAuthHarness(t)
	loop := "http://127.0.0.1:8085/callback"
	app := h.app(client.CreateOAuthApp{Name: "cli", RedirectUris: []string{loop}, Confidential: ptr(false), Trusted: ptr(true)})
	if app.Confidential || sec(app) != "" {
		t.Fatalf("a public app: %+v", app)
	}
	rs, err := h.as(fixture.TokenAlice).RegenerateEnterpriseOAuthAppSecretWithResponse(ctx, "acme", app.ClientId)
	want(t, "a public app's secret", rs, err, 400)
	params := map[string]string{"redirect_uri": loop}
	if st, to := h.browse(fixture.SessionAlice, h.authorizeURL(app.ClientId, params)); st != 303 || to.Query().Get("error") != "invalid_request" ||
		to.Host != "127.0.0.1:8085" || to.Query().Get("state") != "st-1" {
		t.Fatalf("no PKCE: %d %v", st, to)
	}
	params["code_challenge"], params["code_challenge_method"] = challengeOf("short"), "plain"
	if _, to := h.browse(fixture.SessionAlice, h.authorizeURL(app.ClientId, params)); to.Query().Get("error") != "invalid_request" {
		t.Fatalf("plain PKCE: %v", to)
	}
	v := oauth2.GenerateVerifier()
	params["code_challenge"], params["code_challenge_method"] = challengeOf(v), "S256"
	code := func() string {
		_, to := h.browse(fixture.SessionAlice, h.authorizeURL(app.ClientId, params))
		return to.Query().Get("code")
	}
	form := func(c string, kv ...string) url.Values {
		f := url.Values{"grant_type": {"authorization_code"}, "code": {c}, "redirect_uri": {loop}, "client_id": {app.ClientId}}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return f
	}
	if r := h.exchange(server.OAuthLoginTokenPath, form(code()), "", ""); r.status != 400 || r.Error != "invalid_request" {
		t.Fatalf("no verifier: %+v", r)
	}
	if r := h.exchange(server.OAuthLoginTokenPath, form(code(), "code_verifier", oauth2.GenerateVerifier()), "", ""); r.Error != "invalid_grant" {
		t.Fatalf("another verifier: %+v", r)
	}
	if r := h.exchange(server.OAuthLoginTokenPath, form(code(), "code_verifier", v, "client_secret", "x"), "", ""); r.Error != "invalid_client" {
		t.Fatalf("a public app with a secret: %+v", r)
	}
	r := h.exchange(server.OAuthLoginTokenPath, form(code(), "code_verifier", v), "", "")
	if r.status != 200 || r.IDToken == "" || r.Refresh == "" {
		t.Fatalf("a public app's token: %+v", r)
	}
	if rr := h.exchange(server.OAuthLoginTokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {r.Refresh},
		"client_id": {app.ClientId}}, "", ""); rr.status != 200 {
		t.Fatalf("a public app refreshes: %+v", rr)
	}
}

// TestOAuthAuthorizeErrors: an unknown app or address is a page, never a
// redirect; the rest go back to the app.
func TestOAuthAuthorizeErrors(t *testing.T) {
	t.Parallel()
	h := newOAuthHarness(t)
	app := h.app(client.CreateOAuthApp{Name: "Argo CD", RedirectUris: []string{argoCallback}})
	for name, params := range map[string]map[string]string{
		"an unknown app":            {"client_id": uuid.NewString()},
		"no client_id":              {"client_id": ""},
		"a client_id in capitals":   {"client_id": strings.ToUpper(app.ClientId)},
		"an address not registered": {"redirect_uri": "https://evil.example/auth/callback"},
		"a trailing slash":          {"redirect_uri": argoCallback + "/"},
		"a query added":             {"redirect_uri": argoCallback + "?x=1"},
		"no address":                {"redirect_uri": ""},
	} {
		cid := app.ClientId
		if v, ok := params["client_id"]; ok {
			cid = v
			delete(params, "client_id")
		}
		if st, to := h.browse(fixture.SessionAlice, h.authorizeURL(cid, params)); st != 400 || to != nil {
			t.Errorf("%s: %d %v", name, st, to)
		}
	}
	// Another enterprise's person doesn't see acme's app.
	h.session(fixture.Carol, "s-carol", time.Hour)
	if st, _ := h.browse("s-carol", h.authorizeURL(app.ClientId, nil)); st != 400 {
		t.Errorf("another enterprise: %d", st)
	}
	for name, c := range map[string]struct {
		params map[string]string
		err    string
	}{
		"response_type token":     {map[string]string{"response_type": "token"}, "unsupported_response_type"},
		"an unknown scope":        {map[string]string{"scope": "openid nothing"}, "invalid_scope"},
		"no scope":                {map[string]string{"scope": ""}, "invalid_scope"},
		"a bad challenge":         {map[string]string{"code_challenge": "short", "code_challenge_method": "S256"}, "invalid_request"},
		"prompt none, no consent": {map[string]string{"prompt": "none"}, "consent_required"},
	} {
		st, to := h.browse(fixture.SessionAlice, h.authorizeURL(app.ClientId, c.params))
		if st != 303 || to.Host != "argocd.example" || to.Query().Get("error") != c.err || to.Query().Get("state") != "st-1" {
			t.Errorf("%s: %d %v", name, st, to)
		}
	}
	// Turned away: access_denied, back at the app.
	_, to := h.browse(fixture.SessionAlice, h.authorizeURL(app.ClientId, nil))
	d, err := h.ui(fixture.SessionAlice).DenyOAuthAuthorizationWithResponse(ctx, uuid.MustParse(strings.TrimPrefix(to.Path, "/oauth/authorize/")))
	want(t, "deny", d, err, 200)
	if back, _ := url.Parse(d.JSON200.RedirectTo); back.Query().Get("error") != "access_denied" || back.Query().Get("state") != "st-1" {
		t.Fatalf("denied: %v", d.JSON200.RedirectTo)
	}
	if h.srv.Last(t).Event != "oauth.grant.denied" {
		t.Fatalf("audit: %+v", h.srv.Last(t))
	}
	// A frozen person is turned away.
	h.super(`UPDATE principals SET frozen_at = now() WHERE id = $1`, fixture.Bob)
	if st, to := h.browse(fixture.SessionBob, h.authorizeURL(app.ClientId, nil)); st == 303 && strings.HasPrefix(to.Path, "/oauth/authorize/") {
		t.Fatalf("a frozen person: %d %v", st, to)
	}
	// A token endpoint request with no client, or a grant it doesn't serve.
	if r := h.exchange(server.OAuthLoginTokenPath, url.Values{"grant_type": {"authorization_code"}, "code": {"x"}, "redirect_uri": {argoCallback}},
		"", ""); r.status != 401 || r.Error != "invalid_client" {
		t.Fatalf("no client: %+v", r)
	}
	if r := h.exchange(server.OAuthLoginTokenPath, url.Values{"grant_type": {"password"}}, app.ClientId, sec(app)); r.Error != "unsupported_grant_type" {
		t.Fatalf("the password grant: %+v", r)
	}
}

// TestOAuthOrgApp: an org's app always asks, and signs in only those the
// org's IP allowlist (and single sign-on) let in.
func TestOAuthOrgApp(t *testing.T) {
	t.Parallel()
	h := newOAuthHarness(t)
	o, err := h.as(fixture.TokenAlice).CreateOrgOAuthAppWithResponse(ctx, "acme", client.CreateOAuthApp{Name: "ci",
		RedirectUris: []string{argoCallback}})
	want(t, "an org app", o, err, 201)
	cid := o.JSON201.ClientId
	st, to := h.browse(fixture.SessionBob, h.authorizeURL(cid, map[string]string{"scope": "openid groups"}))
	if st != 303 || !strings.HasPrefix(to.Path, "/oauth/authorize/") {
		t.Fatalf("bob signs in: %d %v", st, to)
	}
	rid := uuid.MustParse(strings.TrimPrefix(to.Path, "/oauth/authorize/"))
	g, err := h.ui(fixture.SessionBob).GetOAuthAuthorizationWithResponse(ctx, rid)
	want(t, "the consent page", g, err, 200)
	if g.JSON200.Owner.Kind != "org" || g.JSON200.Owner.Login != "acme" {
		t.Fatalf("the request: %+v", g.JSON200)
	}
	back := h.consent(fixture.SessionBob, to)
	r := h.exchange(server.OAuthLoginTokenPath, url.Values{"grant_type": {"authorization_code"}, "code": {back.Query().Get("code")},
		"redirect_uri": {argoCallback}}, cid, sec(o.JSON201))
	if r.status != 200 || r.IDToken == "" {
		t.Fatalf("bob's token: %+v", r)
	}
	// The org's allowlist, without the test's address: turned away.
	sl, err := h.as(fixture.TokenAlice).SetOrgIPAllowlistWithResponse(ctx, "acme", client.IPAllowlist{Enabled: true,
		Entries: []client.IPAllowlistEntry{{Cidr: "127.0.0.1"}}})
	want(t, "an allowlist", sl, err, 200)
	h.super(`DELETE FROM ip_allowlist_entries WHERE cidr = '127.0.0.1/32'`)
	if st, to := h.browse(fixture.SessionBob, h.authorizeURL(cid, map[string]string{"scope": "openid groups"})); st != 303 ||
		to.Query().Get("error") != "access_denied" {
		t.Fatalf("outside the allowlist: %d %v", st, to)
	}
}

// TestOAuthApps: the apps' own rules: their addresses, who may trust
// them, their names, and who manages them.
func TestOAuthApps(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	for _, bad := range [][]string{
		{"http://argocd.example/cb"}, {"https://*.example/cb"}, {"https://argocd.example/cb#x"}, {"/auth/callback"},
		{"https://argocd.example/cb", "https://argocd.example/cb"}, {"https://user@argocd.example/cb"}, {"javascript:alert(1)"},
		{"http://127.0.0.2/cb"}, {},
	} {
		r, err := alice.CreateEnterpriseOAuthAppWithResponse(ctx, "acme", client.CreateOAuthApp{Name: "x", RedirectUris: bad})
		want(t, "redirect addresses "+strings.Join(bad, " "), r, err, 400)
	}
	for _, good := range []string{"http://localhost:8080/cb", "http://127.0.0.1/cb", "http://[::1]:9000/cb", "https://argocd.example/cb?x=1"} {
		r, err := alice.CreateEnterpriseOAuthAppWithResponse(ctx, "acme", client.CreateOAuthApp{Name: "ok " + good, RedirectUris: []string{good}})
		want(t, "redirect address "+good, r, err, 201)
	}
	if rec := h.srv.Last(t); rec.Event != "oauth.app.created" || !strings.HasPrefix(rec.Resource, "oauth_app:") {
		t.Fatalf("audit: %+v", rec)
	}

	// Only the enterprise's own apps may be trusted.
	o, err := alice.CreateOrgOAuthAppWithResponse(ctx, "acme", client.CreateOAuthApp{Name: "ci", RedirectUris: []string{argoCallback}, Trusted: ptr(true)})
	want(t, "a trusted org app", o, err, 400)
	o, err = alice.CreateOrgOAuthAppWithResponse(ctx, "acme", client.CreateOAuthApp{Name: "ci", RedirectUris: []string{argoCallback}})
	want(t, "an org app", o, err, 201)
	if o.JSON201.Org == nil || *o.JSON201.Org != "acme" || o.JSON201.Trusted {
		t.Fatalf("the org app: %+v", o.JSON201)
	}
	u, err := alice.UpdateOrgOAuthAppWithResponse(ctx, "acme", o.JSON201.ClientId, client.UpdateOAuthApp{Trusted: ptr(true)})
	want(t, "trust an org app", u, err, 400)
	// An org's app isn't the enterprise's, nor the reverse.
	ge, err := alice.GetEnterpriseOAuthAppWithResponse(ctx, "acme", o.JSON201.ClientId)
	want(t, "an org app as the enterprise's", ge, err, 404)

	// One app of a name per owner; the org's and the enterprise's are apart.
	dup, err := alice.CreateOrgOAuthAppWithResponse(ctx, "acme", client.CreateOAuthApp{Name: "ci", RedirectUris: []string{argoCallback}})
	want(t, "a second org app named ci", dup, err, 409)
	ent, err := alice.CreateEnterpriseOAuthAppWithResponse(ctx, "acme", client.CreateOAuthApp{Name: "ci", RedirectUris: []string{argoCallback}})
	want(t, "an enterprise app named ci", ent, err, 201)
	o2, err := alice.CreateOrgOAuthAppWithResponse(ctx, "acme", client.CreateOAuthApp{Name: "cd", RedirectUris: []string{argoCallback}})
	want(t, "another org app", o2, err, 201)
	ren, err := alice.UpdateOrgOAuthAppWithResponse(ctx, "acme", o2.JSON201.ClientId, client.UpdateOAuthApp{Name: ptr("ci")})
	want(t, "renamed onto another", ren, err, 409)
	// A deleted app's name is free again.
	del, err := alice.DeleteOrgOAuthAppWithResponse(ctx, "acme", o.JSON201.ClientId)
	want(t, "delete", del, err, 204)
	ren, err = alice.UpdateOrgOAuthAppWithResponse(ctx, "acme", o2.JSON201.ClientId, client.UpdateOAuthApp{Name: ptr("ci"),
		RedirectUris: &[]string{"https://ci.example/cb"}})
	want(t, "renamed onto a deleted one", ren, err, 200)
	if ren.JSON200.Name != "ci" || !slices.Equal(ren.JSON200.RedirectUris, []string{"https://ci.example/cb"}) {
		t.Fatalf("renamed: %+v", ren.JSON200)
	}

	// Members don't manage them.
	lb, err := bob.ListOrgOAuthAppsWithResponse(ctx, "acme", nil)
	if err != nil || lb.StatusCode() != 403 && lb.StatusCode() != 404 {
		t.Fatalf("a member lists the org's apps: %v %d", err, lb.StatusCode())
	}
	le, err := bob.ListEnterpriseOAuthAppsWithResponse(ctx, "acme", nil)
	if err != nil || le.StatusCode() != 403 && le.StatusCode() != 404 {
		t.Fatalf("a member lists the enterprise's apps: %v %d", err, le.StatusCode())
	}
	cb, err := bob.CreateOrgOAuthAppWithResponse(ctx, "acme", client.CreateOAuthApp{Name: "mine", RedirectUris: []string{argoCallback}})
	if err != nil || cb.StatusCode() != 403 && cb.StatusCode() != 404 {
		t.Fatalf("a member makes an org app: %v %d", err, cb.StatusCode())
	}

	// Pages.
	l1, err := alice.ListEnterpriseOAuthAppsWithResponse(ctx, "acme", &client.ListEnterpriseOAuthAppsParams{Limit: ptr(2)})
	want(t, "a page", l1, err, 200)
	if len(l1.JSON200.Items) != 2 || l1.JSON200.NextCursor == nil {
		t.Fatalf("page 1: %+v", l1.JSON200)
	}
	l2, err := alice.ListEnterpriseOAuthAppsWithResponse(ctx, "acme", &client.ListEnterpriseOAuthAppsParams{Limit: ptr(10), Cursor: l1.JSON200.NextCursor})
	want(t, "the next page", l2, err, 200)
	if len(l2.JSON200.Items) != 3 || l2.JSON200.Items[0].ClientId == l1.JSON200.Items[1].ClientId {
		t.Fatalf("page 2: %+v", l2.JSON200)
	}
	for _, a := range append(l1.JSON200.Items, l2.JSON200.Items...) {
		if a.Org != nil && *a.Org != "" {
			t.Fatalf("an org's app among the enterprise's: %+v", a)
		}
	}
}


// sec is an app's client secret.
func sec(a *client.OAuthAppCreated) string {
	if a.ClientSecret == nil {
		return ""
	}
	return *a.ClientSecret
}
