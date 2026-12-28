package login_test

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/login"
	"github.com/hyperspike/hagane/internal/login/idptest"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

var ctx = context.Background()

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type harness struct {
	t     *testing.T
	idp   *idptest.IdP
	db    *pgtest.DB
	ts    *httptest.Server
	clock *clock
	key   secrets.Sealer
	// git is the fake gitdb sign-in makes people's accounts in, under
	// issuer.
	git    *server.FakeGit
	issuer string
}

// newHarness is Hagane (sign-in and /api) on the fixture, with one IdP for
// enterprise acme on which alice is linked as subject sub-alice.
func newHarness(t *testing.T) *harness {
	t.Helper()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	idp := idptest.Start(t)
	// The client secret is sealed, as the API and hagane idp store it.
	key := secrets.RandomKey()
	const pid = "99999999-9999-4999-8999-999999999999"
	sealed, err := key.Seal(ctx, idp.ClientSecret, secrets.AAD("identity_providers", "client_secret", pid))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO identity_providers (id, enterprise_id, slug, issuer, client_id, client_secret)
		VALUES ($5, $1, 'acme', $2, $3, $4)`,
		fixture.EnterpriseAcme, idp.Issuer, idp.ClientID, sealed, pid); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO external_identities (provider_id, subject, principal_id)
		VALUES ('99999999-9999-4999-8999-999999999999', 'sub-alice', $1)`, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Now()}
	git := server.NewFakeGit(fixture.Now, fixture.Branches, fixture.RepoWidgets, fixture.RepoSite, fixture.RepoHandbook)
	is := issuer.New(d.App, issuer.Options{URL: "https://hagane.test"})
	if err := is.Init(ctx); err != nil {
		t.Fatal(err)
	}
	srv := server.NewServer(&store.Store{Pool: d.App}, git, server.Options{Now: c.now, Issuer: is})
	mux := http.NewServeMux()
	mux.Handle("/api/", server.New(srv))
	ts := httptest.NewUnstartedServer(mux)
	ts.StartTLS()
	t.Cleanup(ts.Close)
	login.New(d.App, login.Options{BaseURL: ts.URL, HTTPClient: idp.Client(), Now: c.now, Secrets: key,
		GitAccount: func(ctx context.Context, id uuid.UUID) {
			if err := srv.UserInGitdb(ctx, id, "login"); err != nil {
				t.Logf("gitdb account: %v", err)
			}
		}}).Register(mux)
	return &harness{t: t, idp: idp, db: d, ts: ts, clock: c, key: key, git: git, issuer: is.URL()}
}

// browser is a cookie-keeping client that trusts both servers.
func (h *harness) browser() *http.Client {
	c := h.idp.Client(h.ts)
	c.Jar, _ = cookiejar.New(nil)
	return c
}

// signIn runs the whole flow as u and returns where it ended.
func (h *harness) signIn(b *http.Client, u idptest.User, returnTo string) *http.Response {
	h.t.Helper()
	h.idp.SignIn(u)
	resp, err := b.Get(h.ts.URL + "/login/acme?return_to=" + url.QueryEscape(returnTo))
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func (h *harness) get(b *http.Client, path string) int {
	h.t.Helper()
	resp, err := b.Get(h.ts.URL + path)
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// lastAuth is the newest authentication audit record.
func (h *harness) lastAuth() (event, login, detail string) {
	h.t.Helper()
	if err := h.db.Super.QueryRow(ctx, `SELECT event, actor_login, detail::text FROM audit_log
		WHERE event LIKE 'auth.%' ORDER BY id DESC LIMIT 1`).Scan(&event, &login, &detail); err != nil {
		h.t.Fatal(err)
	}
	return
}

const widgets = "/api/ui/repos/acme/widgets"

func TestSignInAndOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	b := h.browser()
	if got := h.get(b, widgets); got != 404 {
		t.Fatalf("anonymous sees a private repo: %d", got)
	}
	resp := h.signIn(b, idptest.User{Subject: "sub-alice", PreferredUsername: "alice", AMR: []string{"pwd", "hwk"}, ACR: "phr"}, widgets)
	if resp.StatusCode != 200 || resp.Request.URL.Path != widgets {
		t.Fatalf("sign-in ended at %s with %d", resp.Request.URL, resp.StatusCode)
	}
	ev, who, detail := h.lastAuth()
	if ev != "auth.login" || who != "alice" || !strings.Contains(detail, `"amr": ["pwd", "hwk"]`) || !strings.Contains(detail, `"acr": "phr"`) {
		t.Errorf("audit: %s %s %s", ev, who, detail)
	}
	var amr []string
	_ = h.db.Super.QueryRow(ctx, `SELECT amr FROM credentials WHERE principal_id = $1 AND provider_id IS NOT NULL`, fixture.Alice).Scan(&amr)
	if strings.Join(amr, ",") != "pwd,hwk" {
		t.Errorf("session amr %v", amr)
	}

	var ip, ua string
	_ = h.db.Super.QueryRow(ctx, `SELECT source_ip, user_agent FROM credentials WHERE principal_id = $1 AND provider_id IS NOT NULL`, fixture.Alice).Scan(&ip, &ua)
	if ip != "127.0.0.1" || !strings.HasPrefix(ua, "Go-http-client") {
		t.Errorf("session from %q, %q", ip, ua)
	}

	// The session cookie is for the SPA only: it isn't a bearer token.
	var secret string
	for _, c := range b.Jar.Cookies(mustURL(h.ts.URL)) {
		if c.Name == "__Host-session" {
			secret = c.Value
		}
	}
	req, _ := http.NewRequest("GET", h.ts.URL+"/api/v1/repos/acme/widgets", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	if r, _ := h.idp.Client(h.ts).Do(req); r.StatusCode != 401 {
		t.Errorf("session as a bearer token: %d", r.StatusCode)
	}

	out, err := b.Post(h.ts.URL+"/logout", "", nil)
	if err != nil || out.StatusCode != 204 {
		t.Fatalf("logout: %v %v", out, err)
	}
	if ev, who, _ := h.lastAuth(); ev != "auth.logout" || who != "alice" {
		t.Errorf("audit: %s %s", ev, who)
	}
	// Signed out, and the old cookie is dead even if replayed.
	if got := h.get(b, widgets); got != 404 {
		t.Errorf("after logout: %d", got)
	}
	replay := h.browser()
	replay.Jar.SetCookies(mustURL(h.ts.URL), []*http.Cookie{{Name: "__Host-session", Value: secret, Path: "/", Secure: true}})
	if got := h.get(replay, widgets); got != 404 {
		t.Errorf("replayed cookie: %d", got)
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, c := range []struct {
		name, reason string
		setup        func()
		user         idptest.User
	}{
		{"unknown person", "unknown_user", nil, idptest.User{Subject: "sub-zed", PreferredUsername: "zed"}},
		{"IdP refuses", "idp_error", func() { h.idp.Deny = "access_denied" }, idptest.User{Subject: "sub-alice"}},
		{"replayed nonce", "bad_id_token", func() { h.idp.WrongNonce = true }, idptest.User{Subject: "sub-alice"}},
	} {
		if c.setup != nil {
			c.setup()
		}
		b := h.browser()
		if resp := h.signIn(b, c.user, widgets); resp.StatusCode != 403 {
			t.Errorf("%s: %d", c.name, resp.StatusCode)
		}
		if ev, _, detail := h.lastAuth(); ev != "auth.login.failed" || !strings.Contains(detail, c.reason) {
			t.Errorf("%s: audit %s %s", c.name, ev, detail)
		}
		if got := h.get(b, widgets); got != 404 {
			t.Errorf("%s: signed in anyway: %d", c.name, got)
		}
	}

	// Login CSRF: a callback started in another browser doesn't sign this
	// one in.
	h.idp.SignIn(idptest.User{Subject: "sub-alice"})
	attacker := h.browser()
	var callback string
	attacker.CheckRedirect = func(r *http.Request, _ []*http.Request) error {
		if strings.HasSuffix(r.URL.Path, "/callback") {
			callback = r.URL.String()
			return http.ErrUseLastResponse
		}
		return nil
	}
	if _, err := attacker.Get(h.ts.URL + "/login/acme"); err != nil || callback == "" {
		t.Fatalf("no callback: %v", err)
	}
	victim := h.browser()
	resp, err := victim.Get(callback)
	if err != nil || resp.StatusCode != 403 {
		t.Errorf("foreign callback: %v %v", resp, err)
	}
	if got := h.get(victim, widgets); got != 404 {
		t.Errorf("victim signed in: %d", got)
	}

	// return_to stays on this site.
	b := h.browser()
	if resp := h.signIn(b, idptest.User{Subject: "sub-alice"}, "//evil.example/x"); resp.Request.URL.Host != mustURL(h.ts.URL).Host {
		t.Errorf("redirected off-site to %s", resp.Request.URL)
	}
	if got := h.get(b, "/nope"); got != 404 {
		t.Errorf("%d", got)
	}
	if got := h.get(h.browser(), "/login/nobody"); got != 404 {
		t.Errorf("unknown IdP: %d", got)
	}
	// The app can write only authentication events this way.
	if _, err := h.db.App.Exec(ctx, `SELECT hagane_audit_auth('99999999-9999-4999-8999-999999999999', NULL,
		'repo.deleted', 'mallory', '', '', '{}', now())`); err == nil {
		t.Error("hagane_audit_auth wrote a non-auth event")
	}
}

func TestProvisioning(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.db.Super.Exec(ctx, `UPDATE identity_providers SET auto_provision = true`); err != nil {
		t.Fatal(err)
	}
	b := h.browser()
	h.signIn(b, idptest.User{Subject: "sub-erin", PreferredUsername: "erin", Name: "Erin E"}, "/")
	ev, who, detail := h.lastAuth()
	if ev != "auth.login" || who != "erin" || !strings.Contains(detail, "provisioned") {
		t.Fatalf("audit: %s %s %s", ev, who, detail)
	}
	// erin is in acme's enterprise (internal repos), not in the org.
	if got := h.get(b, "/api/ui/repos/acme/handbook"); got != 200 {
		t.Errorf("internal repo: %d", got)
	}
	if got := h.get(b, widgets); got != 404 {
		t.Errorf("private repo: %d", got)
	}
	// Signing in again is the same person, even with a new username.
	h.signIn(h.browser(), idptest.User{Subject: "sub-erin", PreferredUsername: "erin2"}, "/")
	if ev, who, detail := h.lastAuth(); ev != "auth.login" || who != "erin" || !strings.Contains(detail, "signed_in") {
		t.Errorf("second sign-in: %s %s %s", ev, who, detail)
	}
	for _, c := range []struct{ name, login, reason string }{
		{"a taken name", "Alice", "taken_login"},
		{"an org's name", "acme", "taken_login"},
		{"a name gitdb refuses", "Not Valid", "invalid_login"},
	} {
		h.signIn(h.browser(), idptest.User{Subject: "sub-" + c.reason + c.login, PreferredUsername: c.login}, "/")
		if ev, _, detail := h.lastAuth(); ev != "auth.login.failed" || !strings.Contains(detail, c.reason) {
			t.Errorf("%s: %s %s", c.name, ev, detail)
		}
	}
}

func TestSessionLimits(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := idptest.User{Subject: "sub-alice", PreferredUsername: "alice"}

	// Idle: two hours without use ends the session; use keeps it alive.
	b := h.browser()
	h.signIn(b, alice, "/")
	for range 3 {
		h.clock.advance(90 * time.Minute)
		if got := h.get(b, widgets); got != 200 {
			t.Fatalf("in use: %d", got)
		}
	}
	// ...until the twelve-hour lifetime.
	h.clock.advance(90 * time.Minute) // 6h
	for range 5 {
		h.clock.advance(80 * time.Minute)
		h.get(b, widgets)
	}
	if got := h.get(b, widgets); got != 404 {
		t.Errorf("past the lifetime: %d", got)
	}
	b = h.browser()
	h.signIn(b, alice, "/")
	h.clock.advance(121 * time.Minute)
	if got := h.get(b, widgets); got != 404 {
		t.Errorf("idle: %d", got)
	}

	// Disabling the IdP ends its sessions.
	b = h.browser()
	h.signIn(b, alice, "/")
	if _, err := h.db.Super.Exec(ctx, `UPDATE identity_providers SET disabled_at = now()`); err != nil {
		t.Fatal(err)
	}
	if got := h.get(b, widgets); got != 404 {
		t.Errorf("disabled IdP's session: %d", got)
	}
	if got := h.get(h.browser(), "/login/acme"); got != 404 {
		t.Errorf("disabled IdP's sign-in: %d", got)
	}
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

// TestSubjectClaim: an IdP whose sub doesn't match what SCIM provisioned
// (Entra's is pairwise) names another claim as the subject.
func TestSubjectClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.db.Super.Exec(ctx, `UPDATE identity_providers SET subject_claim = 'oid'`); err != nil {
		t.Fatal(err)
	}
	resp := h.signIn(h.browser(), idptest.User{Subject: "pairwise-1", PreferredUsername: "alice",
		Extra: map[string]any{"oid": "sub-alice"}}, widgets)
	if resp.StatusCode != 200 || resp.Request.URL.Path != widgets {
		t.Fatalf("sign-in by oid ended at %s with %d", resp.Request.URL, resp.StatusCode)
	}
	if ev, who, detail := h.lastAuth(); ev != "auth.login" || who != "alice" || !strings.Contains(detail, `"subject": "sub-alice"`) {
		t.Errorf("audit: %s %s %s", ev, who, detail)
	}
	resp = h.signIn(h.browser(), idptest.User{Subject: "sub-alice", PreferredUsername: "alice"}, widgets)
	if resp.StatusCode != 403 {
		t.Errorf("sign-in without the oid claim: %d", resp.StatusCode)
	}
	if ev, _, detail := h.lastAuth(); ev != "auth.login.failed" || !strings.Contains(detail, "no_subject") {
		t.Errorf("audit: %s %s", ev, detail)
	}
}

// TestEntra: an Entra provider takes the subject from oid, and only from
// its own tenant. The store pins its issuer to the tenant's; the mock IdP
// can't have that issuer, so this test lifts the pin and checks tid alone.
func TestEntra(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const tenant = "11111111-2222-4333-8444-555555555555"
	if _, err := h.db.Super.Exec(ctx, `ALTER TABLE identity_providers DROP CONSTRAINT identity_providers_entra`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Super.Exec(ctx, `UPDATE identity_providers SET kind = 'entra', tenant_id = $1, subject_claim = 'oid'`, tenant); err != nil {
		t.Fatal(err)
	}
	user := func(tid string) idptest.User {
		return idptest.User{Subject: "pairwise-1", PreferredUsername: "alice", Extra: map[string]any{"oid": "sub-alice", "tid": tid}}
	}
	if resp := h.signIn(h.browser(), user(tenant), widgets); resp.StatusCode != 200 || resp.Request.URL.Path != widgets {
		t.Fatalf("sign-in from the tenant ended at %s with %d", resp.Request.URL, resp.StatusCode)
	}
	// An Entra sign-in makes the gitdb account, as any other.
	h.wantGitdb("alice", fixture.Alice)
	if resp := h.signIn(h.browser(), user("99999999-2222-4333-8444-555555555555"), widgets); resp.StatusCode != 403 {
		t.Errorf("sign-in from another tenant: %d", resp.StatusCode)
	}
	if ev, _, detail := h.lastAuth(); ev != "auth.login.failed" || !strings.Contains(detail, "wrong_tenant") {
		t.Errorf("audit: %s %s", ev, detail)
	}
}

// TestEntraPinned: the store won't hold an Entra provider open to other
// tenants, or with a subject other than oid.
func TestEntraPinned(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const tenant = "11111111-2222-4333-8444-555555555555"
	// Each its own client id, so only the pin can refuse it.
	add := func(slug, iss, claim, tid string) error {
		_, err := h.db.Super.Exec(ctx, `INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id, kind, tenant_id, subject_claim)
			VALUES ($1, $2, $3, $2, 'entra', nullif($4, ''), $5)`, fixture.EnterpriseAcme, slug, iss, tid, claim)
		if err != nil && !strings.Contains(err.Error(), "identity_providers_entra") {
			t.Errorf("%s: refused for another reason: %v", slug, err)
		}
		return err
	}
	if err := add("ok", "https://login.microsoftonline.com/"+tenant+"/v2.0", "oid", tenant); err != nil {
		t.Fatalf("a pinned Entra provider: %v", err)
	}
	for name, c := range map[string][3]string{
		"common":         {"https://login.microsoftonline.com/common/v2.0", "oid", tenant},
		"organizations":  {"https://login.microsoftonline.com/organizations/v2.0", "oid", ""},
		"another tenant": {"https://login.microsoftonline.com/99999999-2222-4333-8444-555555555555/v2.0", "oid", tenant},
		"sub":            {"https://login.microsoftonline.com/" + tenant + "/v2.0", "sub", tenant},
		"no tenant":      {"https://login.microsoftonline.com/" + tenant + "/v2.0", "oid", ""},
	} {
		if err := add("x-"+strings.ReplaceAll(name, " ", "-"), c[0], c[1], c[2]); err == nil {
			t.Errorf("%s: an Entra provider the store should refuse", name)
		}
	}
}

func TestRequiredACR(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.db.Super.Exec(ctx, `UPDATE identity_providers SET required_acr = '{phr,phrh}' WHERE slug = 'acme'`); err != nil {
		t.Fatal(err)
	}
	b := h.browser()
	resp := h.signIn(b, idptest.User{Subject: "sub-alice", PreferredUsername: "alice", ACR: "pwd"}, widgets)
	if resp.StatusCode != 403 {
		t.Fatalf("a password sign-in: %d", resp.StatusCode)
	}
	if h.idp.ACRValues != "phr phrh" {
		t.Errorf("acr_values %q", h.idp.ACRValues)
	}
	if ev, _, detail := h.lastAuth(); ev != "auth.login.failed" || !strings.Contains(detail, "acr_insufficient") {
		t.Errorf("audit: %s %s", ev, detail)
	}
	if got := h.get(b, widgets); got != 404 {
		t.Errorf("after the refusal: %d", got)
	}
	resp = h.signIn(b, idptest.User{Subject: "sub-alice", PreferredUsername: "alice", ACR: "phrh"}, widgets)
	if resp.StatusCode != 200 {
		t.Fatalf("a phishing-resistant sign-in: %d", resp.StatusCode)
	}
}

func TestOrgSSOSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.db.Super.Exec(ctx, `INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id)
		VALUES ($1, 'other', $2, 'other-client')`, fixture.EnterpriseAcme, h.idp.Issuer); err != nil {
		t.Fatal(err)
	}
	require := func(slug string) {
		t.Helper()
		if _, err := h.db.Super.Exec(ctx, `UPDATE orgs SET sso_provider_id = (SELECT id FROM identity_providers WHERE slug = $1)
			WHERE id = $2`, slug, fixture.OrgAcme); err != nil {
			t.Fatal(err)
		}
	}
	b := h.browser()
	if resp := h.signIn(b, idptest.User{Subject: "sub-alice", PreferredUsername: "alice"}, widgets); resp.StatusCode != 200 {
		t.Fatalf("sign-in: %d", resp.StatusCode)
	}
	require("other")
	if got := h.get(b, widgets); got != 403 {
		t.Errorf("a session from another provider: %d", got)
	}
	require("acme")
	if got := h.get(b, widgets); got != 200 {
		t.Errorf("a session from the org's provider: %d", got)
	}
}

// TestSignInEmail: the provider's address is kept only when it says it's
// verified, and goes when it no longer does.
func TestSignInEmail(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, c := range []struct {
		claims map[string]any
		want   string
	}{
		{map[string]any{"email": "alice@example.com", "email_verified": true}, "alice@example.com"},
		{map[string]any{"email": "eve@example.com", "email_verified": false}, ""},
		{map[string]any{"email": "alice@example.com", "email_verified": "true"}, "alice@example.com"},
		{map[string]any{"email": "eve@example.com"}, ""},
	} {
		h.signIn(h.browser(), idptest.User{Subject: "sub-alice", PreferredUsername: "alice", Extra: c.claims}, "/api/v1/user")
		var got string
		if err := h.db.Super.QueryRow(ctx, `SELECT email FROM external_identities WHERE subject = 'sub-alice'`).Scan(&got); err != nil || got != c.want {
			t.Errorf("%v: %q, want %q (%v)", c.claims, got, c.want, err)
		}
	}
}
