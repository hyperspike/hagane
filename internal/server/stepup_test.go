package server_test

import (
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// idpSession makes alice a session of an acme identity provider, as
// sign-in would, which signed in there ago before the fixture's now.
func (h *harness) idpSession(secret string, ago time.Duration) string {
	h.t.Helper()
	var id string
	if err := h.srv.DB.Super.QueryRow(ctx, `WITH p AS (
			INSERT INTO identity_providers (id, enterprise_id, slug, issuer, client_id)
			VALUES (gen_random_uuid(), $1, 'acme-idp', 'https://idp.example', 'hagane')
			ON CONFLICT (slug) DO UPDATE SET slug = excluded.slug RETURNING id)
		INSERT INTO credentials (principal_id, kind, secret_hash, created_at, provider_id, authenticated_at)
		SELECT $2, 'session', sha256($3::bytea), $4, p.id, $4 FROM p RETURNING id`,
		fixture.EnterpriseAcme, fixture.Alice, secret, fixture.Now.Add(-ago)).Scan(&id); err != nil {
		h.t.Fatal(err)
	}
	return id
}

func TestStepUpPublicise(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.idpSession("sess-old", time.Hour)
	h.idpSession("sess-new", time.Minute)
	patch := func(session string, b client.UpdateRepository) *client.UpdateRepositoryResponse {
		t.Helper()
		c := h.ui(session)
		g, err := c.GetRepositoryWithResponse(ctx, "acme", "widgets")
		want(t, "get", g, err, 200)
		tag := g.HTTPResponse.Header.Get("ETag")
		r, err := c.UpdateRepositoryWithResponse(ctx, "acme", "widgets", &client.UpdateRepositoryParams{IfMatch: &tag}, b)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	// Describing it is everyday; making it public is risky.
	if r := patch("sess-old", client.UpdateRepository{Description: ptr("Widgets.")}); r.StatusCode() != 200 {
		t.Fatalf("describe: %d %s", r.StatusCode(), r.Body)
	}
	r := patch("sess-old", client.UpdateRepository{Visibility: ptr(client.Public)})
	if r.StatusCode() != 403 || r.ApplicationproblemJSONDefault == nil || r.ApplicationproblemJSONDefault.Code == nil ||
		*r.ApplicationproblemJSONDefault.Code != "step_up_required" || *r.ApplicationproblemJSONDefault.SignIn != "/login/acme-idp/step-up" {
		t.Fatalf("publicise with an old sign-in: %d %s", r.StatusCode(), r.Body)
	}
	if r := patch("sess-new", client.UpdateRepository{Visibility: ptr(client.Public)}); r.StatusCode() != 200 {
		t.Fatalf("publicise with a recent sign-in: %d %s", r.StatusCode(), r.Body)
	}
	// A token isn't asked: making it was the risky part.
	g, err := h.as(fixture.TokenAlice).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "get", g, err, 200)
	tag := g.HTTPResponse.Header.Get("ETag")
	if _, err := h.as(fixture.TokenAlice).UpdateRepositoryWithResponse(ctx, "acme", "widgets", &client.UpdateRepositoryParams{IfMatch: &tag},
		client.UpdateRepository{Visibility: ptr(client.Private)}); err != nil {
		t.Fatal(err)
	}
}

func TestSessionSettings(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	g, err := alice.GetSessionSettingsWithResponse(ctx, "acme")
	want(t, "get", g, err, 200)
	if g.JSON200.StepUpMaxAge != 900 || g.JSON200.DeviceBoundSessions {
		t.Fatalf("defaults %+v", g.JSON200)
	}
	u, err := alice.UpdateSessionSettingsWithResponse(ctx, "acme", client.UpdateSessionSettings{StepUpMaxAge: ptr(7200)})
	want(t, "update", u, err, 200)
	if u.JSON200.StepUpMaxAge != 7200 {
		t.Fatalf("max age %d", u.JSON200.StepUpMaxAge)
	}
	u, err = alice.UpdateSessionSettingsWithResponse(ctx, "acme", client.UpdateSessionSettings{DeviceBoundSessions: ptr(true)})
	want(t, "dbsc on", u, err, 200)
	if !u.JSON200.DeviceBoundSessions || u.JSON200.StepUpMaxAge != 7200 {
		t.Fatalf("dbsc on: %+v", u.JSON200)
	}
	// An hour-old sign-in is now recent enough.
	h.idpSession("sess-hour", time.Hour)
	c := h.ui("sess-hour")
	r, err := c.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "ci"})
	want(t, "token", r, err, 201)
	if b, err := h.as(fixture.TokenBob).UpdateSessionSettingsWithResponse(ctx, "acme", client.UpdateSessionSettings{StepUpMaxAge: ptr(60)}); err != nil || b.StatusCode() != 403 {
		t.Fatalf("bob changes them: %v %d", err, b.StatusCode())
	}
	if b, _ := alice.UpdateSessionSettingsWithResponse(ctx, "acme", client.UpdateSessionSettings{StepUpMaxAge: ptr(10)}); b.StatusCode() != 400 {
		t.Fatalf("a max age of 10 s: %d", b.StatusCode())
	}
}

func TestFindingStepUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sid := h.idpSession("sess-risky", time.Minute)
	var fid string
	if err := h.srv.DB.Super.QueryRow(ctx, `INSERT INTO security_findings (enterprise_id, rule_id, severity, group_key, mode,
			principal_id, credential_id, first_at, last_at)
		VALUES ($1, 'new-network', 'medium', 'credential:' || $3::text, 'enforce', $2, $3::uuid, now(), now()) RETURNING id`,
		fixture.EnterpriseAcme, fixture.Alice, sid).Scan(&fid); err != nil {
		t.Fatal(err)
	}
	var done string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT hagane_finding_step_up($1, $2)`, fid, fixture.Now).Scan(&done); err != nil {
		t.Fatal(err)
	}
	if done != "credential:"+sid {
		t.Fatalf("marked %q", done)
	}
	// Every write of that session asks now, even an everyday one; its
	// reads, and the person's other sessions, go on.
	c := h.ui("sess-risky")
	r, err := c.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "x", From: "main"})
	if err != nil || r.StatusCode() != 403 {
		t.Fatalf("marked session writes: %v %d %s", err, r.StatusCode(), r.Body)
	}
	g, err := c.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "marked session reads", g, err, 200)
	other, err := h.ui(fixture.SessionAlice).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "y", From: "main"})
	want(t, "another session writes", other, err, 201)
	var ev string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT event FROM audit_log WHERE event = 'security.step_up_required'`).Scan(&ev); err != nil {
		t.Fatalf("not audited: %v", err)
	}
}

// TestStepUpExfiltration: webhooks, push mirrors and role changes are risky
// (Dan, 2026-12-29): making a hook or a mirror, pointing a hook somewhere
// new or at confidential events, and changing what a role grants.
func TestStepUpExfiltration(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.idpSession("sess-old", time.Hour)
	h.idpSession("sess-new", time.Minute)
	old, fresh := h.pk("sess-old"), h.pk("sess-new")
	refused := func(what string, status int, out map[string]any) {
		t.Helper()
		if status != 403 || out["code"] != "step_up_required" || out["sign_in"] != "/login/acme-idp/step-up" {
			t.Errorf("%s with an old sign-in: %d %v", what, status, out)
		}
	}
	hook := map[string]any{"url": "https://hooks.example/a", "events": []string{"*"}}
	s, out := old.do("POST", "/repos/acme/widgets/hooks", hook)
	refused("repo hook", s, out)
	s, out = old.do("POST", "/orgs/acme/hooks", hook)
	refused("org hook", s, out)
	s, out = old.do("POST", "/repos/acme/widgets/mirrors", map[string]any{"direction": "push", "url": "https://backup.example/w.git"})
	refused("push mirror", s, out)
	// Making a role grants nobody anything; changing one grants its holders.
	if s, out := old.do("POST", "/enterprises/acme/roles", map[string]any{"level": "repo", "name": "triage",
		"permissions": []string{"repo.metadata.read", "repo.contents.read", "repo.branches.write"}}); s != 201 {
		t.Fatalf("create role: %d %v", s, out)
	}
	perms := map[string]any{"permissions": []string{"repo.metadata.read", "repo.contents.read"}}
	s, out = old.do("PATCH", "/enterprises/acme/roles/repo/triage", perms)
	refused("role", s, out)

	s, out = fresh.do("POST", "/repos/acme/widgets/hooks", hook)
	if s != 201 {
		t.Fatalf("repo hook with a recent sign-in: %d %v", s, out)
	}
	path := "/repos/acme/widgets/hooks/" + out["id"].(string)
	if s, out := fresh.do("PATCH", "/enterprises/acme/roles/repo/triage", perms); s != 200 {
		t.Errorf("role with a recent sign-in: %d %v", s, out)
	}

	// Changing a hook is everyday, unless it sends somewhere new or sends
	// confidential events.
	if s, out := old.do("PATCH", path, map[string]any{"active": false, "url": "https://hooks.example/a"}); s != 200 {
		t.Errorf("pause, same url: %d %v", s, out)
	}
	s, out = old.do("PATCH", path, map[string]any{"url": "https://elsewhere.example/b"})
	refused("new url", s, out)
	s, out = old.do("PATCH", path, map[string]any{"confidential": true})
	refused("confidential", s, out)
	if s, out := fresh.do("PATCH", path, map[string]any{"url": "https://elsewhere.example/b"}); s != 200 {
		t.Errorf("new url with a recent sign-in: %d %v", s, out)
	}
}
