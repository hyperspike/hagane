package login_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/login/idptest"
)

var alice = idptest.User{Subject: "sub-alice", PreferredUsername: "alice", ACR: "phr"}

// send is a same-origin request from the browser b, and its status and
// problem code.
func (h *harness) send(b *http.Client, method, path, body string) (int, map[string]any, http.Header) {
	h.t.Helper()
	req, _ := http.NewRequest(method, h.ts.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := b.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, resp.Header
}

// stepUp runs /login/acme/step-up as u and returns where it ended.
func (h *harness) stepUp(b *http.Client, u idptest.User, returnTo string) *http.Response {
	h.t.Helper()
	h.idp.SignIn(u)
	resp, err := b.Get(h.ts.URL + "/login/acme/step-up?return_to=" + url.QueryEscape(returnTo))
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

// age makes alice's sessions have signed in at the IdP an hour ago.
func (h *harness) age() {
	h.t.Helper()
	if _, err := h.db.Super.Exec(ctx, `UPDATE credentials SET authenticated_at = now() - interval '1 hour', created_at = now() - interval '1 hour'
		WHERE principal_id = $1 AND kind = 'session' AND provider_id IS NOT NULL`, fixture.Alice); err != nil {
		h.t.Fatal(err)
	}
}

const newToken = `{"name":"ci"}`

func TestStepUpRiskyOperation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.db.Super.Exec(ctx, `UPDATE identity_providers SET required_acr = '{phr}' WHERE slug = 'acme'`); err != nil {
		t.Fatal(err)
	}
	b := h.browser()
	h.signIn(b, alice, "/")
	// Just signed in: a risky operation goes through.
	if got, p, _ := h.send(b, "POST", "/api/ui/user/tokens", newToken); got != 201 {
		t.Fatalf("fresh session: %d %v", got, p)
	}
	h.age()
	got, p, _ := h.send(b, "POST", "/api/ui/user/tokens", newToken)
	if got != 403 || p["code"] != "step_up_required" || p["sign_in"] != "/login/acme/step-up" {
		t.Fatalf("stale session: %d %v", got, p)
	}
	// An ordinary write doesn't ask.
	if got, p, _ := h.send(b, "POST", "/api/ui/repos/acme/widgets/branches", `{"name":"ok","from":"main"}`); got != 201 {
		t.Errorf("ordinary write: %d %v", got, p)
	}

	var before string
	_ = h.db.Super.QueryRow(ctx, `SELECT id FROM credentials WHERE principal_id = $1 AND kind = 'session' AND provider_id IS NOT NULL`, fixture.Alice).Scan(&before)
	resp := h.stepUp(b, alice, "/settings/tokens")
	if resp.Request.URL.Path != "/settings/tokens" {
		t.Fatalf("step-up ended at %s (%d)", resp.Request.URL, resp.StatusCode)
	}
	if h.idp.Prompt != "login" || h.idp.MaxAge != "0" || h.idp.ACRValues != "phr" {
		t.Errorf("asked prompt=%q max_age=%q acr_values=%q", h.idp.Prompt, h.idp.MaxAge, h.idp.ACRValues)
	}
	if ev, who, _ := h.lastAuth(); ev != "auth.step_up" || who != "alice" {
		t.Errorf("audit: %s %s", ev, who)
	}
	// The same session, not a new one.
	var n int
	_ = h.db.Super.QueryRow(ctx, `SELECT count(*) FROM credentials WHERE principal_id = $1 AND kind = 'session' AND provider_id IS NOT NULL`, fixture.Alice).Scan(&n)
	if n != 1 {
		t.Errorf("%d sessions after step-up, want the one", n)
	}
	if got, p, _ := h.send(b, "POST", "/api/ui/user/tokens", newToken); got != 201 {
		t.Errorf("after step-up: %d %v", got, p)
	}
}

func TestStepUpRefusals(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	b := h.browser()
	h.signIn(b, alice, "/")
	h.age()
	for _, c := range []struct {
		name, reason string
		setup        func()
		user         idptest.User
	}{
		{"no auth_time", "no_auth_time", func() { h.idp.NoAuthTime = true }, alice},
		{"remembered, not asked", "stale_auth", func() { h.idp.StaleAuth = true }, alice},
		{"someone else", "wrong_person", nil, idptest.User{Subject: "sub-zed", PreferredUsername: "zed"}},
	} {
		if c.setup != nil {
			c.setup()
		}
		resp := h.stepUp(b, c.user, "/")
		if resp.StatusCode != 403 {
			t.Errorf("%s: %d", c.name, resp.StatusCode)
		}
		if ev, _, detail := h.lastAuth(); ev != "auth.step_up.failed" || !strings.Contains(detail, c.reason) {
			t.Errorf("%s: audit %s %s", c.name, ev, detail)
		}
		if got, _, _ := h.send(b, "POST", "/api/ui/user/tokens", newToken); got != 403 {
			t.Errorf("%s: the session stepped up anyway: %d", c.name, got)
		}
	}
	// A browser without a session of the provider signs in afresh.
	fresh := h.browser()
	if resp := h.stepUp(fresh, alice, "/x"); resp.Request.URL.Path != "/x" {
		t.Fatalf("fresh step-up ended at %s", resp.Request.URL)
	}
	if ev, _, _ := h.lastAuth(); ev != "auth.login" {
		t.Errorf("fresh step-up: %s", ev)
	}
}

func TestStepUpMarked(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	b := h.browser()
	h.signIn(b, alice, "/")
	// A rule or a shared signal marked the person: each write of theirs
	// needs a sign-in after it, reads go on.
	h.age()
	if _, err := h.db.Super.Exec(ctx, `UPDATE principals SET step_up_after = now() - interval '2 seconds' WHERE id = $1`, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	if got := h.get(b, widgets); got != 200 {
		t.Errorf("marked session reads: %d", got)
	}
	got, p, _ := h.send(b, "POST", "/api/ui/repos/acme/widgets/branches", `{"name":"m1","from":"main"}`)
	if got != 403 || p["code"] != "step_up_required" || !strings.Contains(p["detail"].(string), "unusual") {
		t.Fatalf("marked session writes: %d %v", got, p)
	}
	// Its tokens are refused writes too, with RFC 9470's challenge.
	req, _ := http.NewRequest("POST", h.ts.URL+"/api/v1/repos/acme/widgets/branches", strings.NewReader(`{"name":"m2","from":"main"}`))
	req.Header.Set("Authorization", "Bearer "+fixture.TokenAlice)
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.idp.Client(h.ts).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "insufficient_user_authentication") {
		t.Errorf("marked person's token: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	// Signing out other sessions stays possible.
	if out := h.stepUp(b, alice, "/"); out.Request.URL.Path != "/" {
		t.Fatalf("step-up ended at %s (%d)", out.Request.URL, out.StatusCode)
	}
	if got, p, _ := h.send(b, "POST", "/api/ui/repos/acme/widgets/branches", `{"name":"m3","from":"main"}`); got != 201 {
		t.Errorf("after step-up: %d %v", got, p)
	}
	resp, err = h.idp.Client(h.ts).Do(func() *http.Request {
		r, _ := http.NewRequest("POST", h.ts.URL+"/api/v1/repos/acme/widgets/branches", strings.NewReader(`{"name":"m4","from":"main"}`))
		r.Header.Set("Authorization", "Bearer "+fixture.TokenAlice)
		r.Header.Set("Content-Type", "application/json")
		return r
	}())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Errorf("token after its person stepped up: %d", resp.StatusCode)
	}
}

func TestSAMLStepUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := h.withSAML("")
	b := h.browser()
	p.signIn(persistent("alice@acme.example"))
	action, form := h.samlStart(b, widgets)
	if resp, body := h.samlPost(b, action, form); resp.StatusCode != 200 {
		t.Fatalf("SAML sign-in: %d %s", resp.StatusCode, body)
	}
	if p.forced {
		t.Errorf("an ordinary sign-in forced authentication")
	}
	if _, err := h.db.Super.Exec(ctx, `UPDATE credentials SET authenticated_at = now() - interval '1 hour', created_at = now() - interval '1 hour'
		WHERE principal_id = $1 AND kind = 'session' AND provider_id IS NOT NULL`, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	got, pr, _ := h.send(b, "POST", "/api/ui/user/tokens", newToken)
	if got != 403 || pr["code"] != "step_up_required" || pr["sign_in"] != "/login/acme-saml/step-up" {
		t.Fatalf("stale SAML session: %d %v", got, pr)
	}
	// The IdP's session is as old as the Hagane session: not asked again.
	p.signIn(persistent("alice@acme.example"))
	p.mu.Lock()
	p.session.CreateTime = time.Now().Add(-time.Hour)
	p.mu.Unlock()
	action, form = h.samlFrom(b, "/login/acme-saml/step-up?return_to=/")
	if !p.forced {
		t.Errorf("step-up without ForceAuthn")
	}
	if resp, _ := h.samlPost(b, action, form); resp.StatusCode != 403 {
		t.Errorf("a remembered sign-in stepped up: %d", resp.StatusCode)
	}
	p.signIn(persistent("alice@acme.example"))
	action, form = h.samlFrom(b, "/login/acme-saml/step-up?return_to=/after")
	if resp, body := h.samlPost(b, action, form); resp.Request.URL.Path != "/after" {
		t.Fatalf("step-up ended at %s (%d): %s", resp.Request.URL, resp.StatusCode, body)
	}
	if ev, who, _ := h.lastAuth(); ev != "auth.step_up" || who != "alice" {
		t.Errorf("audit: %s %s", ev, who)
	}
	if got, pr, _ := h.send(b, "POST", "/api/ui/user/tokens", newToken); got != 201 {
		t.Errorf("after step-up: %d %v", got, pr)
	}
}

