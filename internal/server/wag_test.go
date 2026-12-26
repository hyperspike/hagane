package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// Workload authorization grants (docs/design/wag.md): a fake agent
// platform's issuer signs grants for its agents.

const wagIssuer = "https://platform.example/issuers/acme"

func wagKeys(t *testing.T, ss ...signer) *client.JWKS {
	t.Helper()
	set := jose.JSONWebKeySet{}
	for _, s := range ss {
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: &s.key.PublicKey, KeyID: s.kid, Algorithm: "ES256", Use: "sig"})
	}
	raw, _ := json.Marshal(set)
	var out client.JWKS
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return &out
}

// grantClaims are a grant's claims; edit to break one.
type grantClaims struct {
	jwt.Claims
	Tenant    string `json:"tenant,omitempty"`
	AudTenant string `json:"aud_tenant,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	AgentID   string `json:"agent_id,omitempty"`
	Nickname  string `json:"nickname,omitempty"`
	Scope     string `json:"scope,omitempty"`
}

func (h *harness) grantClaims(agent, jti string) grantClaims {
	now := h.now()
	return grantClaims{
		Claims: jwt.Claims{Issuer: wagIssuer, Subject: "wimse://platform.example/agent/" + agent, Audience: jwt.Audience{servertest.BaseURL},
			IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now.Add(-15 * time.Second)),
			Expiry: jwt.NewNumericDate(now.Add(45 * time.Second)), ID: jti},
		Workspace: "wrkspc_1", AgentID: agent, Nickname: "Triage",
	}
}

func (s signer) grant(t *testing.T, c grantClaims, typ string) string {
	t.Helper()
	sig, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: s.key},
		(&jose.SignerOptions{}).WithType(jose.ContentType(typ)).WithHeader("kid", s.kid))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := jwt.Signed(sig).Claims(c).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

type tokenAnswer struct {
	status int
	Token  string `json:"access_token"`
	Type   string `json:"token_type"`
	Expiry int    `json:"expires_in"`
	Scope  string `json:"scope"`
	Error  string `json:"error"`
	Desc   string `json:"error_description"`
}

// exchange posts a grant to the token endpoint.
func (h *harness) exchange(t *testing.T, form url.Values) tokenAnswer {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, server.OAuthTokenPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.srv.OAuthToken().ServeHTTP(rec, req)
	var out tokenAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("token endpoint: %d %s", rec.Code, rec.Body)
	}
	out.status = rec.Code
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("token endpoint without no-store: %v", rec.Header())
	}
	return out
}

func grantForm(assertion, scope string) url.Values {
	f := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {assertion},
		"resource": {servertest.BaseURL + "/mcp"}}
	if scope != "" {
		f.Set("scope", scope)
	}
	return f
}

// bobCoder is bob's agent in acme, with write on widgets.
func (h *harness) bobCoder(t *testing.T) {
	t.Helper()
	r, err := h.as(fixture.TokenBob).CreateAgentWithResponse(ctx, "acme", client.CreateAgent{Login: "bob-coder",
		Repositories: ptr([]client.AgentRepository{{Repository: "widgets", Role: "write"}})})
	want(t, "bob creates an agent", r, err, 201)
}

func (h *harness) trustIssuer(t *testing.T, ss ...signer) client.AgentIssuer {
	t.Helper()
	r, err := h.as(fixture.TokenAlice).CreateAgentIssuerWithResponse(ctx, "acme", client.CreateAgentIssuer{Issuer: wagIssuer,
		Platform: client.AgentIssuerPlatform("other"), Jwks: wagKeys(t, ss...)})
	want(t, "trust the issuer", r, err, 201)
	return *r.JSON201
}

func TestAgentIssuers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	k1 := newSigner(t, "k1")

	is := h.trustIssuer(t, k1)
	if !is.Pasted || len(is.Keys) != 1 || is.Keys[0].Kid != "k1" || is.Platform != "other" {
		t.Fatalf("issuer %+v", is)
	}
	if a := h.srv.Last(t); a.Event != "enterprise.agentissuer.created" {
		t.Fatalf("audit %+v", a)
	}
	r, err := alice.CreateAgentIssuerWithResponse(ctx, "acme", client.CreateAgentIssuer{Issuer: wagIssuer,
		Platform: client.AgentIssuerPlatform("other"), Jwks: wagKeys(t, k1)})
	want(t, "trust it again", r, err, 409)
	r, err = alice.CreateAgentIssuerWithResponse(ctx, "acme", client.CreateAgentIssuer{Issuer: "https://evil.example/issuers/x",
		Platform: client.AgentIssuerPlatform("anthropic"), Jwks: wagKeys(t, k1)})
	want(t, "an Anthropic issuer elsewhere", r, err, 400)
	r, err = h.as(fixture.TokenBob).CreateAgentIssuerWithResponse(ctx, "acme", client.CreateAgentIssuer{Issuer: "https://b.example/i",
		Platform: client.AgentIssuerPlatform("other"), Jwks: wagKeys(t, k1)})
	if err != nil || r.StatusCode() != 403 && r.StatusCode() != 404 {
		t.Fatalf("bob trusts an issuer: %v %v", r.StatusCode(), err)
	}

	// An Anthropic issuer's tenant is its last segment; its keys are discovered.
	k2 := newSigner(t, "k2")
	serve := []signer{k2}
	var ep *httptest.Server
	confIssuer := ""
	ep = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/issuers/iss_1/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": confIssuer, "jwks_uri": ep.URL + "/jwks"})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(wagKeys(t, serve...))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ep.Close)
	h.srv.SPIFFEClient.Transport = ep.Client().Transport
	found := ep.URL + "/issuers/iss_1"
	confIssuer = "https://someone.else/"
	r, err = alice.CreateAgentIssuerWithResponse(ctx, "acme", client.CreateAgentIssuer{Issuer: found, Platform: client.AgentIssuerPlatform("other")})
	want(t, "an issuer whose configuration names another", r, err, 400)
	confIssuer = found
	r, err = alice.CreateAgentIssuerWithResponse(ctx, "acme", client.CreateAgentIssuer{Issuer: found, Platform: client.AgentIssuerPlatform("other"),
		Tenant: ptr("iss_1")})
	want(t, "a discovered issuer", r, err, 201)
	if d := r.JSON201; d.Pasted || len(d.Keys) != 1 || d.Keys[0].Kid != "k2" || d.RefreshedAt == nil || d.Tenant != "iss_1" {
		t.Fatalf("issuer %+v", d)
	}

	// The issuer rotates its keys: a grant with a new kid fetches them again.
	h.bobCoder(t)
	b, err := h.as(fixture.TokenBob).SetAgentWagWithResponse(ctx, "acme", "bob-coder", client.SetWagBinding{Issuer: found, AgentId: "agent_9"})
	want(t, "bind", b, err, 200)
	k3 := newSigner(t, "k3")
	serve = []signer{k3}
	c := h.grantClaims("agent_9", "jti-rot")
	c.Issuer, c.Tenant = found, "iss_1"
	if a := h.exchange(t, grantForm(k3.grant(t, c, "oauth-wag+jwt"), "")); a.status != 200 {
		t.Fatalf("a grant after rotation: %+v", a)
	}
	c.ID, c.Tenant = "jti-ten", "iss_2"
	if a := h.exchange(t, grantForm(k3.grant(t, c, "oauth-wag+jwt"), "")); a.status != 400 || a.Error != "invalid_grant" {
		t.Fatalf("another tenant: %+v", a)
	}

	l, err := alice.ListAgentIssuersWithResponse(ctx, "acme")
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) != 2 {
		t.Fatalf("issuers %+v", l.JSON200.Items)
	}
	d, err := alice.DeleteAgentIssuerWithResponse(ctx, "acme", r.JSON201.Id)
	want(t, "stop trusting it", d, err, 204)
	if a := h.srv.Last(t); a.Event != "enterprise.agentissuer.deleted" {
		t.Fatalf("audit %+v", a)
	}
	g, err := alice.GetAgentIssuerWithResponse(ctx, "acme", r.JSON201.Id)
	want(t, "get it", g, err, 404)
}

func TestWagGrant(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	k1, other := newSigner(t, "k1"), newSigner(t, "k1")
	h.trustIssuer(t, k1)
	h.bobCoder(t)

	b, err := bob.SetAgentWagWithResponse(ctx, "acme", "bob-coder", client.SetWagBinding{Issuer: "https://nobody.example/", AgentId: "agent_1"})
	want(t, "bind to an untrusted issuer", b, err, 400)
	b, err = bob.SetAgentWagWithResponse(ctx, "acme", "bob-coder", client.SetWagBinding{Issuer: wagIssuer, AgentId: "agent_1",
		Scopes: &[]string{"repo:read", "issues:read"}, Repositories: &[]string{"widgets"}})
	want(t, "bob binds his agent", b, err, 200)
	if a := h.srv.Last(t); a.Event != "agent.wag.bound" {
		t.Fatalf("audit %+v", a)
	}
	ag, err := bob.GetAgentWithResponse(ctx, "acme", "bob-coder")
	want(t, "get the agent", ag, err, 200)
	if w := ag.JSON200.Wag; w.AgentId != "agent_1" || w.Issuer != wagIssuer || w.Repositories == nil || len(*w.Repositories) != 1 || (*w.Repositories)[0] != "widgets" {
		t.Fatalf("binding %+v", w)
	}
	cb, err := h.as(fixture.TokenAlice).CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "triage"})
	want(t, "a bot", cb, err, 201)
	bb, err := h.as(fixture.TokenAlice).SetBotWagWithResponse(ctx, "acme", "triage", client.SetWagBinding{Issuer: wagIssuer, AgentId: "agent_1"})
	want(t, "bind a second principal to agent_1", bb, err, 409)

	// A grant becomes a 15-minute token of the agent's.
	c := h.grantClaims("agent_1", "jti-1")
	g1 := k1.grant(t, c, "oauth-wag+jwt")
	tok := h.exchange(t, grantForm(g1, "repo:read"))
	if tok.status != 200 || tok.Type != "Bearer" || tok.Expiry != 900 || tok.Scope != "repo:read" || tok.Token == "" {
		t.Fatalf("token %+v", tok)
	}
	if strings.Contains(tok.Token, ".") {
		t.Fatal("a wag token is opaque")
	}
	rp, err := h.as(tok.Token).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "read widgets as the outside agent", rp, err, 200)
	var kind, run string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT kind, run FROM credentials WHERE principal_id = (SELECT id FROM principals WHERE login = 'bob-coder') AND kind = 'wag'`).Scan(&kind, &run); err != nil || run != "wag:agent_1" {
		t.Fatalf("credential %s %s %v", kind, run, err)
	}
	var sub string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT sub FROM agent_wag_bindings WHERE agent_id = 'agent_1'`).Scan(&sub); err != nil ||
		sub != c.Subject {
		t.Fatalf("sub %q %v", sub, err)
	}

	// Each check refuses.
	refused := func(what string, form url.Values, code string) {
		t.Helper()
		if a := h.exchange(t, form); a.status != 400 || a.Error != code {
			t.Fatalf("%s: %+v", what, a)
		}
	}
	refused("a replayed grant", grantForm(g1, ""), "invalid_grant")
	refused("a scope outside the binding", grantForm(k1.grant(t, h.grantClaims("agent_1", "jti-s"), "oauth-wag+jwt"), "pulls:write"), "invalid_scope")
	refused("an unknown scope", grantForm(k1.grant(t, h.grantClaims("agent_1", "jti-u"), "oauth-wag+jwt"), "nope"), "invalid_scope")
	refused("an unbound agent", grantForm(k1.grant(t, h.grantClaims("agent_2", "jti-2"), "oauth-wag+jwt"), ""), "invalid_grant")
	refused("another key", grantForm(other.grant(t, h.grantClaims("agent_1", "jti-k"), "oauth-wag+jwt"), ""), "invalid_grant")
	refused("a plain JWT", grantForm(k1.grant(t, h.grantClaims("agent_1", "jti-t"), "JWT"), ""), "invalid_grant")
	bad := h.grantClaims("agent_1", "jti-a")
	bad.Audience = jwt.Audience{servertest.BaseURL + "/mcp"}
	refused("another audience", grantForm(k1.grant(t, bad, "oauth-wag+jwt"), ""), "invalid_grant")
	bad = h.grantClaims("agent_1", "jti-a2")
	bad.Audience = jwt.Audience{servertest.BaseURL, "https://other.example"}
	refused("two audiences", grantForm(k1.grant(t, bad, "oauth-wag+jwt"), ""), "invalid_grant")
	bad = h.grantClaims("agent_1", "jti-e")
	bad.Expiry = jwt.NewNumericDate(h.now().Add(-10 * time.Second))
	refused("an expired grant", grantForm(k1.grant(t, bad, "oauth-wag+jwt"), ""), "invalid_grant")
	bad = h.grantClaims("agent_1", "jti-l")
	bad.Expiry = jwt.NewNumericDate(h.now().Add(5 * time.Minute))
	refused("a long grant", grantForm(k1.grant(t, bad, "oauth-wag+jwt"), ""), "invalid_grant")
	bad = h.grantClaims("agent_1", "jti-i")
	bad.Issuer = "https://platform.example/issuers/other"
	refused("an untrusted issuer", grantForm(k1.grant(t, bad, "oauth-wag+jwt"), ""), "invalid_grant")
	bad = h.grantClaims("agent_1", "jti-at")
	bad.AudTenant = "other"
	refused("another enterprise's aud_tenant", grantForm(k1.grant(t, bad, "oauth-wag+jwt"), ""), "invalid_grant")
	f := grantForm(k1.grant(t, h.grantClaims("agent_1", "jti-r"), "oauth-wag+jwt"), "")
	f.Set("resource", "https://elsewhere.example/mcp")
	refused("another resource", f, "invalid_target")
	f.Set("grant_type", "client_credentials")
	refused("another grant type", f, "unsupported_grant_type")

	// Renewals overlap: the token before stays good until it expires.
	tok2 := h.exchange(t, grantForm(k1.grant(t, h.grantClaims("agent_1", "jti-3"), "oauth-wag+jwt"), ""))
	if tok2.status != 200 || tok2.Scope != "issues:read repo:read" && tok2.Scope != "repo:read issues:read" {
		t.Fatalf("renewed %+v", tok2)
	}
	for _, s := range []string{tok.Token, tok2.Token} {
		rp, err := h.as(s).GetRepositoryWithResponse(ctx, "acme", "widgets")
		want(t, "both tokens are good", rp, err, 200)
	}
	// The binding's repositories narrow it (as any token: what a repo's
	// visibility gives everyone, it keeps).
	var narrowed bool
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT bool_and(repo_ids = ARRAY[$1::uuid]) FROM credentials WHERE kind = 'wag'`,
		fixture.RepoWidgets).Scan(&narrowed); err != nil || !narrowed {
		t.Fatalf("wag tokens' repos: %v %v", narrowed, err)
	}

	// The MCP gateway wants a token, and says where to get one.
	mcp := h.srv.MCPAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	for _, auth := range []string{"", "Bearer nope", "Bearer " + tok2.Token} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		mcp.ServeHTTP(rec, req)
		if auth == "Bearer "+tok2.Token {
			if rec.Code != 204 {
				t.Fatalf("mcp with a wag token: %d", rec.Code)
			}
			continue
		}
		if rec.Code != 401 || !strings.Contains(rec.Header().Get("WWW-Authenticate"),
			`resource_metadata="`+servertest.BaseURL+server.MCPResourceMetadataPath+`"`) {
			t.Fatalf("mcp %q: %d %v", auth, rec.Code, rec.Header())
		}
	}
	rec := httptest.NewRecorder()
	h.srv.OAuthMetadata().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	var md map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &md)
	if md["issuer"] != servertest.BaseURL || md["token_endpoint"] != servertest.BaseURL+"/oauth/token" {
		t.Fatalf("metadata %v", md)
	}
	rec = httptest.NewRecorder()
	h.srv.MCPResourceMetadata().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, server.MCPResourceMetadataPath, nil))
	md = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &md)
	if md["resource"] != servertest.BaseURL+"/mcp" {
		t.Fatalf("resource metadata %v", md)
	}

	// A frozen agent gets no token.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET frozen_at = now(), frozen_reason = 'test' WHERE login = 'bob-coder'`); err != nil {
		t.Fatal(err)
	}
	refused("a frozen agent", grantForm(k1.grant(t, h.grantClaims("agent_1", "jti-f"), "oauth-wag+jwt"), ""), "invalid_grant")
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET frozen_at = NULL, frozen_reason = '' WHERE login = 'bob-coder'`); err != nil {
		t.Fatal(err)
	}

	// Unbinding revokes its tokens at once.
	d, err := bob.DeleteAgentWagWithResponse(ctx, "acme", "bob-coder")
	want(t, "unbind", d, err, 204)
	if a := h.srv.Last(t); a.Event != "agent.wag.unbound" {
		t.Fatalf("audit %+v", a)
	}
	rp, err = h.as(tok2.Token).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "an unbound agent's token", rp, err, 401)
	refused("an unbound agent", grantForm(k1.grant(t, h.grantClaims("agent_1", "jti-4"), "oauth-wag+jwt"), ""), "invalid_grant")
	d, err = bob.DeleteAgentWagWithResponse(ctx, "acme", "bob-coder")
	want(t, "unbind again", d, err, 404)
}

// TestWagIssuerDeleted: no longer trusting an issuer unbinds its agents
// and revokes their tokens.
func TestWagIssuerDeleted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	k1 := newSigner(t, "k1")
	is := h.trustIssuer(t, k1)
	h.bobCoder(t)
	b, err := h.as(fixture.TokenBob).SetAgentWagWithResponse(ctx, "acme", "bob-coder", client.SetWagBinding{Issuer: wagIssuer, AgentId: "agent_1"})
	want(t, "bind", b, err, 200)
	tok := h.exchange(t, grantForm(k1.grant(t, h.grantClaims("agent_1", "jti-1"), "oauth-wag+jwt"), ""))
	if tok.status != 200 || tok.Scope != "" {
		t.Fatalf("token %+v", tok)
	}
	rp, err := h.as(tok.Token).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "read widgets", rp, err, 200)
	d, err := h.as(fixture.TokenAlice).DeleteAgentIssuerWithResponse(ctx, "acme", is.Id)
	want(t, "stop trusting the issuer", d, err, 204)
	rp, err = h.as(tok.Token).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "its agent's token", rp, err, 401)
	ag, err := h.as(fixture.TokenBob).GetAgentWithResponse(ctx, "acme", "bob-coder")
	want(t, "get the agent", ag, err, 200)
	if ag.JSON200.Wag != nil {
		t.Fatalf("still bound: %+v", ag.JSON200.Wag)
	}
}

// TestWagTrustBoundary: an outside agent's renewals overlap, and its taint
// is its run's (wag:<agent_id>): what it read through the older token
// refuses a write through the newer while both are live.
func TestWagTrustBoundary(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sql := func(q string, args ...any) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	k1 := newSigner(t, "k1")
	h.trustIssuer(t, k1)
	h.bobCoder(t)
	sql(`INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org)
		VALUES ('88888888-8888-4888-8888-888888888888', $1, 'outside', 'Outside', 'outside')`, fixture.EnterpriseAcme)
	sql(`INSERT INTO repos (id, enterprise_id, org_id, name, visibility, default_branch, object_format, created_at, updated_at)
		VALUES ('99999999-9999-4999-8999-999999999999', $1, '88888888-8888-4888-8888-888888888888', 'lib', 'public', 'main', 'sha1', now(), now())`,
		fixture.EnterpriseAcme)
	sql(`INSERT INTO repo_grants (repo_id, principal_id, role_id)
		SELECT $1, p.id, r.id FROM principals p JOIN roles r ON r.enterprise_id IS NULL AND r.level = 'repo' AND r.name = 'write'
		WHERE p.login IN ('bob', 'bob-coder')`, fixture.RepoSite)
	b, err := h.as(fixture.TokenBob).SetAgentWagWithResponse(ctx, "acme", "bob-coder", client.SetWagBinding{Issuer: wagIssuer, AgentId: "agent_1"})
	want(t, "bind", b, err, 200)
	older := h.exchange(t, grantForm(k1.grant(t, h.grantClaims("agent_1", "jti-1"), "oauth-wag+jwt"), ""))
	newer := h.exchange(t, grantForm(k1.grant(t, h.grantClaims("agent_1", "jti-2"), "oauth-wag+jwt"), ""))
	if older.status != 200 || newer.status != 200 {
		t.Fatalf("tokens %+v %+v", older, newer)
	}
	o, n := h.as(older.Token), h.as(newer.Token)
	if r, err := n.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "untainted"}); err != nil || r.StatusCode() != 201 {
		t.Fatalf("an untainted write: %v %d", err, r.StatusCode())
	}
	l, err := o.ListIssuesWithResponse(ctx, "outside", "lib", nil)
	want(t, "the outside org's issues, through the older token", l, err, 200)
	g, err := o.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "the private widgets, through the older token", g, err, 200)
	r, err := n.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "tainted"})
	if err != nil || r.StatusCode() != 403 || code(t, r.Body) != "trust_boundary" {
		t.Fatalf("a write through the newer token: %v %d %s", err, r.StatusCode(), r.Body)
	}
}

// TestWagSignals (wag.md §4): every token request is an auth.grant
// signal; a replayed grant freezes the outside agent (grant-replay, in
// enforce), unbound agents of a trusted issuer are noticed, and so is a
// bound agent's grant from a new workspace. Its taint shows on its page,
// and its sponsor clears it.
func TestWagSignals(t *testing.T) {
	t.Parallel()
	h := newSignalsHarness(t)
	srv, alice, bob := h.srv.Server, h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO gitdb_cursors VALUES ('signals.detect', $1, now())`,
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)+"/0"); err != nil {
		t.Fatal(err)
	}
	k1 := newSigner(t, "k1")
	h.trustIssuer(t, k1)
	h.bobCoder(t)
	b, err := bob.SetAgentWagWithResponse(ctx, "acme", "bob-coder", client.SetWagBinding{Issuer: wagIssuer, AgentId: "agent_1"})
	want(t, "bind", b, err, 200)
	mode := client.SecurityRuleEnforce
	u, err := alice.UpdateEnterpriseSecurityRuleWithResponse(ctx, "acme", "grant-replay", nil, client.UpdateSecurityRule{Mode: &mode})
	want(t, "grant-replay enforces", u, err, 200)

	g1 := k1.grant(t, h.grantClaims("agent_1", "jti-1"), "oauth-wag+jwt")
	if tok := h.exchange(t, grantForm(g1, "")); tok.status != 200 {
		t.Fatalf("grant %+v", tok)
	}
	if tok := h.exchange(t, grantForm(g1, "")); tok.Error != "invalid_grant" {
		t.Fatalf("replay %+v", tok)
	}
	for _, a := range []string{"u1", "u2", "u3", "u4", "u5"} {
		if tok := h.exchange(t, grantForm(k1.grant(t, h.grantClaims(a, "jti-"+a), "oauth-wag+jwt"), "")); tok.Error != "invalid_grant" {
			t.Fatalf("unbound %s %+v", a, tok)
		}
	}
	// Forged: another key, so only claimed.
	forged := newSigner(t, "k1").grant(t, h.grantClaims("agent_1", "jti-f"), "oauth-wag+jwt")
	if tok := h.exchange(t, grantForm(forged, "")); tok.Error != "invalid_grant" {
		t.Fatalf("forged %+v", tok)
	}
	if err := srv.FlushSignals(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := h.srv.SignalsSuper.Query(ctx, `SELECT outcome, coalesce(detail->>'reason', ''), detail->>'verified', principal_id IS NOT NULL, run,
		credential_id IS NOT NULL FROM signals WHERE class = 'auth.grant' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var outcome, reason, verified, run string
		var who, cred bool
		if err := rows.Scan(&outcome, &reason, &verified, &who, &run, &cred); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{outcome, reason, verified, strconv.FormatBool(who), run, strconv.FormatBool(cred)}, "/"))
	}
	if len(got) != 8 || got[0] != "allowed//true/true/wag:agent_1/true" || got[1] != "refused/replay/true/true/wag:agent_1/false" ||
		got[2] != "refused/unbound/true/false/wag:u1/false" || got[7] != "refused/signature/false/false/wag:agent_1/false" {
		t.Fatalf("signals %q", got)
	}
	if err := srv.DetectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	findings := func() map[string]client.SecurityFinding {
		t.Helper()
		l, err := alice.ListEnterpriseSecurityFindingsWithResponse(ctx, "acme", nil)
		want(t, "findings", l, err, 200)
		out := map[string]client.SecurityFinding{}
		for _, f := range l.JSON200.Items {
			out[f.Rule+" "+f.Group] = f
		}
		return out
	}
	fs := findings()
	var pid string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT id FROM principals WHERE login = 'bob-coder'`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if f, ok := fs["grant-replay principal:"+pid]; !ok || f.Response != "froze_principal" || f.Severity != "critical" {
		t.Fatalf("grant-replay %+v", fs)
	}
	if f, ok := fs["grant-unbound issuer:"+wagIssuer]; !ok || f.Count != 5 || f.Response != "notified" {
		t.Fatalf("grant-unbound %+v", fs)
	}
	for k := range fs {
		if strings.HasPrefix(k, "grant-new-workspace") || strings.HasPrefix(k, "grant-refusals") {
			t.Fatalf("raised %s", k)
		}
	}
	// Frozen, its grants are refused.
	if tok := h.exchange(t, grantForm(k1.grant(t, h.grantClaims("agent_1", "jti-2"), "oauth-wag+jwt"), "")); tok.Error != "invalid_grant" {
		t.Fatalf("frozen %+v", tok)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET frozen_at = NULL, frozen_finding = NULL WHERE id = $1`, pid); err != nil {
		t.Fatal(err)
	}

	// A new workspace, a second on (the baseline reads earlier grants).
	srv.Advance(time.Second)
	c := h.grantClaims("agent_1", "jti-3")
	c.Workspace = "wrkspc_2"
	if tok := h.exchange(t, grantForm(k1.grant(t, c, "oauth-wag+jwt"), "")); tok.status != 200 {
		t.Fatalf("new workspace %+v", tok)
	}
	if err := srv.FlushSignals(ctx); err != nil {
		t.Fatal(err)
	}
	if err := srv.DetectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	fs = findings()
	if f, ok := fs["grant-new-workspace principal:"+pid]; !ok || f.Actor != "bob-coder" {
		t.Fatalf("grant-new-workspace %+v", fs)
	}
	if _, ok := fs["grant-new-workspace issuer:"+wagIssuer]; !ok {
		t.Fatalf("grant-new-workspace by issuer %+v", fs)
	}

	// Its taint, on its page; bob, its sponsor, clears it.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO agent_runs (run, principal_id, untrusted, updated_at) VALUES ($1, $2, 'issues:outside/lib', $3)`,
		"run:"+pid+":wag:agent_1", pid, h.now()); err != nil {
		t.Fatal(err)
	}
	a, err := bob.GetAgentWithResponse(ctx, "acme", "bob-coder")
	want(t, "the agent", a, err, 200)
	if a.JSON200.Wag == nil || a.JSON200.Wag.Taint == nil || a.JSON200.Wag.Taint.Untrusted != "issues:outside/lib" ||
		!a.JSON200.Wag.Taint.Until.Equal(h.now().Add(24*time.Hour)) {
		t.Fatalf("taint %+v", a.JSON200.Wag)
	}
	cl, err := h.as(fixture.TokenCarol).ClearAgentWagTaintWithResponse(ctx, "acme", "bob-coder")
	if err != nil || cl.StatusCode() < 400 {
		t.Fatalf("carol clears: %v %d", err, cl.StatusCode())
	}
	cl, err = bob.ClearAgentWagTaintWithResponse(ctx, "acme", "bob-coder")
	want(t, "bob clears", cl, err, 204)
	if r := h.srv.Last(t); r.Event != "agent.wag.untainted" {
		t.Fatalf("audit %+v", r)
	}
	a, err = bob.GetAgentWithResponse(ctx, "acme", "bob-coder")
	want(t, "the agent", a, err, 200)
	if a.JSON200.Wag.Taint != nil {
		t.Fatalf("still tainted %+v", a.JSON200.Wag.Taint)
	}
}

// TestWagWorkspaces (wag.md §2.2): bob binds a platform workspace; its
// agents' first grants wait for an owner. Alice approves one, which
// becomes bob's agent with the binding's repo roles, and rejects
// another. Unbinding the workspace leaves the approved agent bound.
func TestWagWorkspaces(t *testing.T) {
	t.Parallel()
	h := newSignalsHarness(t)
	srv, alice, bob, dave := h.srv.Server, h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO gitdb_cursors VALUES ('signals.detect', $1, now())`,
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)+"/0"); err != nil {
		t.Fatal(err)
	}
	k1 := newSigner(t, "k1")
	h.trustIssuer(t, k1)

	bad, err := bob.CreateWagWorkspaceWithResponse(ctx, "acme", client.CreateWagWorkspace{Issuer: "https://nobody.example/", Workspace: "wrkspc_1"})
	want(t, "an untrusted issuer", bad, err, 400)
	bad, err = bob.CreateWagWorkspaceWithResponse(ctx, "acme", client.CreateWagWorkspace{Issuer: wagIssuer, Workspace: "wrkspc_1",
		As: ptr(client.WagWorkspaceBot)})
	want(t, "bob binds bots", bad, err, 403)
	bad, err = alice.CreateWagWorkspaceWithResponse(ctx, "acme", client.CreateWagWorkspace{Issuer: wagIssuer, Workspace: "wrkspc_b",
		As: ptr(client.WagWorkspaceBot), Grants: &[]client.AgentRepository{{Repository: "widgets", Role: "write"}}})
	want(t, "bots with repo roles", bad, err, 400)
	cw, err := bob.CreateWagWorkspaceWithResponse(ctx, "acme", client.CreateWagWorkspace{Issuer: wagIssuer, Workspace: "wrkspc_1",
		Scopes: &[]string{"repo:read"}, Grants: &[]client.AgentRepository{{Repository: "widgets", Role: "write"}}})
	want(t, "bob binds a workspace", cw, err, 201)
	ws := cw.JSON201
	if ws.As != client.WagWorkspaceAgent || ws.Sponsor != "bob" || len(ws.Grants) != 1 || ws.Grants[0].Repository != "widgets" || ws.Pending != 0 {
		t.Fatalf("workspace %+v", ws)
	}
	if a := h.srv.Last(t); a.Event != "agent.wag.workspace.bound" {
		t.Fatalf("audit %+v", a)
	}
	again, err := dave.CreateWagWorkspaceWithResponse(ctx, "acme", client.CreateWagWorkspace{Issuer: wagIssuer, Workspace: "wrkspc_1"})
	want(t, "bound twice", again, err, 409)

	// Agent 9's grant waits, and asking again changes nothing.
	for i := range 2 {
		if tok := h.exchange(t, grantForm(k1.grant(t, h.grantClaims("agent_9", "jti-9-"+strconv.Itoa(i)), "oauth-wag+jwt"), "")); tok.Error != "invalid_grant" {
			t.Fatalf("pending %+v", tok)
		}
	}
	rq, err := dave.ListWagRequestsWithResponse(ctx, "acme", nil)
	want(t, "dave reads the requests", rq, err, 200)
	if len(rq.JSON200.Items) != 1 || rq.JSON200.Items[0].AgentId != "agent_9" || rq.JSON200.Items[0].Nickname != "Triage" ||
		rq.JSON200.Items[0].State != client.WagRequestPending {
		t.Fatalf("requests %+v", rq.JSON200.Items)
	}
	r9 := rq.JSON200.Items[0].Id
	ap, err := bob.ApproveWagRequestWithResponse(ctx, "acme", r9, client.ApproveWagRequest{Login: "triage-9"})
	want(t, "bob approves", ap, err, 403)
	ap, err = alice.ApproveWagRequestWithResponse(ctx, "acme", r9, client.ApproveWagRequest{Login: "bob"})
	want(t, "a login taken", ap, err, 409)
	ap, err = alice.ApproveWagRequestWithResponse(ctx, "acme", r9, client.ApproveWagRequest{Login: "triage-9"})
	want(t, "alice approves", ap, err, 201)
	if ap.JSON201.Login != "triage-9" || ap.JSON201.As != client.WagWorkspaceAgent {
		t.Fatalf("approved %+v", ap.JSON201)
	}
	if a := h.srv.Last(t); a.Event != "agent.wag.approved" {
		t.Fatalf("audit %+v", a)
	}
	ag, err := bob.GetAgentWithResponse(ctx, "acme", "triage-9")
	want(t, "bob's new agent", ag, err, 200)
	if ag.JSON200.OnBehalfOf != "bob" || ag.JSON200.DisplayName != "Triage" || ag.JSON200.Wag == nil ||
		ag.JSON200.Wag.AgentId != "agent_9" || len(ag.JSON200.Repositories) != 1 || ag.JSON200.Wag.Scopes == nil {
		t.Fatalf("agent %+v %+v", ag.JSON200, ag.JSON200.Wag)
	}
	tok := h.exchange(t, grantForm(k1.grant(t, h.grantClaims("agent_9", "jti-9-2"), "oauth-wag+jwt"), ""))
	if tok.status != 200 || tok.Scope != "repo:read" {
		t.Fatalf("approved agent's grant %+v", tok)
	}
	rd, err := h.as(tok.Token).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "it reads widgets", rd, err, 200)
	ap, err = alice.ApproveWagRequestWithResponse(ctx, "acme", r9, client.ApproveWagRequest{Login: "triage-9b"})
	want(t, "approved twice", ap, err, 404)

	// Agent 10, rejected, stays refused.
	if tok := h.exchange(t, grantForm(k1.grant(t, h.grantClaims("agent_10", "jti-10-0"), "oauth-wag+jwt"), "")); tok.Error != "invalid_grant" {
		t.Fatalf("pending %+v", tok)
	}
	rq, err = alice.ListWagRequestsWithResponse(ctx, "acme", nil)
	want(t, "requests", rq, err, 200)
	if len(rq.JSON200.Items) != 1 || rq.JSON200.Items[0].AgentId != "agent_10" {
		t.Fatalf("requests %+v", rq.JSON200.Items)
	}
	rj, err := dave.RejectWagRequestWithResponse(ctx, "acme", rq.JSON200.Items[0].Id)
	want(t, "dave rejects", rj, err, 403)
	rj, err = alice.RejectWagRequestWithResponse(ctx, "acme", rq.JSON200.Items[0].Id)
	want(t, "alice rejects", rj, err, 204)
	if a := h.srv.Last(t); a.Event != "agent.wag.rejected" {
		t.Fatalf("audit %+v", a)
	}
	rj, err = alice.RejectWagRequestWithResponse(ctx, "acme", rq.JSON200.Items[0].Id)
	want(t, "rejected twice", rj, err, 409)
	if tok := h.exchange(t, grantForm(k1.grant(t, h.grantClaims("agent_10", "jti-10-1"), "oauth-wag+jwt"), "")); tok.Error != "invalid_grant" {
		t.Fatalf("rejected %+v", tok)
	}
	all := "all"
	rq, err = alice.ListWagRequestsWithResponse(ctx, "acme", &client.ListWagRequestsParams{State: &all})
	want(t, "all requests", rq, err, 200)
	if len(rq.JSON200.Items) != 1 || rq.JSON200.Items[0].State != client.WagRequestRejected || rq.JSON200.Items[0].DecidedBy == nil || *rq.JSON200.Items[0].DecidedBy != "alice" ||
		rq.JSON200.Items[0].DecidedAt == nil {
		t.Fatalf("all requests %+v", rq.JSON200.Items)
	}

	// The signals: waiting agents are noticed by grant-pending, not as
	// unbound ones.
	if err := srv.FlushSignals(ctx); err != nil {
		t.Fatal(err)
	}
	var reasons []string
	rows, err := h.srv.SignalsSuper.Query(ctx, `SELECT coalesce(detail->>'reason', '') FROM signals WHERE class = 'auth.grant' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		reasons = append(reasons, r)
	}
	if strings.Join(reasons, ",") != "pending,pending,,pending,rejected" {
		t.Fatalf("reasons %q", reasons)
	}
	if err := srv.DetectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	fl, err := alice.ListOrgSecurityFindingsWithResponse(ctx, "acme", &client.ListOrgSecurityFindingsParams{Rule: ptr("grant-pending")})
	want(t, "the org's findings", fl, err, 200)
	// One finding a day per issuer; its count follows at most a minute
	// apart, and the requests are the list to act on.
	if len(fl.JSON200.Items) != 1 || fl.JSON200.Items[0].Count < 1 || fl.JSON200.Items[0].Org != "acme" {
		t.Fatalf("grant-pending %+v", fl.JSON200.Items)
	}

	// Unbound, the workspace's agents go, but the approved one stays.
	ls, err := bob.ListWagWorkspacesWithResponse(ctx, "acme")
	want(t, "workspaces", ls, err, 200)
	if len(ls.JSON200.Items) != 1 {
		t.Fatalf("workspaces %+v", ls.JSON200.Items)
	}
	dl, err := dave.DeleteWagWorkspaceWithResponse(ctx, "acme", ws.Id)
	want(t, "dave unbinds", dl, err, 403)
	dl, err = bob.DeleteWagWorkspaceWithResponse(ctx, "acme", ws.Id)
	want(t, "bob unbinds", dl, err, 204)
	if a := h.srv.Last(t); a.Event != "agent.wag.workspace.unbound" {
		t.Fatalf("audit %+v", a)
	}
	dl, err = bob.DeleteWagWorkspaceWithResponse(ctx, "acme", ws.Id)
	want(t, "unbound twice", dl, err, 404)
	if tok := h.exchange(t, grantForm(k1.grant(t, h.grantClaims("agent_9", "jti-9-3"), "oauth-wag+jwt"), "")); tok.status != 200 {
		t.Fatalf("approved, after unbinding %+v", tok)
	}
	rq, err = alice.ListWagRequestsWithResponse(ctx, "acme", &client.ListWagRequestsParams{State: &all})
	want(t, "requests", rq, err, 200)
	if len(rq.JSON200.Items) != 0 {
		t.Fatalf("requests %+v", rq.JSON200.Items)
	}
}
