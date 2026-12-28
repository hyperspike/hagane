package server_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

const sessionDave = "sess-dave"

// TestImpersonation: an enterprise owner's browser session sees Hagane as
// dave, read-only unless it acts; never reaches his tokens, keys or
// security page; is audited with alice as the actor and dave as
// on_behalf_of; dave is told; and it ends when ended or on time.
func TestImpersonation(t *testing.T) {
	t.Parallel()
	h := newEmailHarness(t)
	h.exec(`INSERT INTO credentials (principal_id, kind, secret_hash) VALUES ($1, 'session', $2)`, fixture.Dave, fixture.Hash(sessionDave))
	alice, bob, dave := h.ui(fixture.SessionAlice), h.ui(fixture.SessionBob), h.ui(sessionDave)
	reason := "Dave can't see widgets and asked us to look"
	start := func(c *client.ClientWithResponses, b client.StartImpersonation, code int) *client.StartImpersonationResponse {
		t.Helper()
		r, err := c.StartImpersonationWithResponse(ctx, "acme", b)
		want(t, "start", r, err, code)
		return r
	}
	ok := client.StartImpersonation{Login: "dave", Reason: reason}

	// Only from a browser session, by one who may, of a person who may be.
	if r, err := h.as(fixture.TokenAlice).StartImpersonationWithResponse(ctx, "acme", ok); err != nil || r.StatusCode() != 404 {
		t.Fatalf("a token starts one: %v %d", err, r.StatusCode())
	}
	start(bob, ok, 403)
	start(alice, client.StartImpersonation{Login: "dave", Reason: "because"}, 400)
	start(alice, client.StartImpersonation{Login: "dave", Reason: reason, Minutes: ptr(61)}, 400)
	start(alice, client.StartImpersonation{Login: "alice", Reason: reason}, 409)
	start(alice, client.StartImpersonation{Login: "agent-bob", Reason: reason}, 404)
	start(alice, client.StartImpersonation{Login: "carol", Reason: reason}, 404) // another enterprise

	// alice sees widgets; dave doesn't, and nor does alice as dave.
	if r, err := alice.GetRepositoryWithResponse(ctx, "acme", "widgets"); err != nil || r.StatusCode() != 200 {
		t.Fatalf("alice reads widgets: %v %d", err, r.StatusCode())
	}
	im := start(alice, ok, 201).JSON201
	if !im.Active || im.Admin != "alice" || im.Subject != "dave" || im.Mode != client.ImpersonationRead ||
		im.EndsAt.Sub(im.StartedAt) != 30*time.Minute {
		t.Fatalf("started %+v", im)
	}
	start(alice, ok, 403) // one at a time: as dave, alice holds no admin permission
	a := h.srv.Last(t)
	if a.Event != "impersonation.started" || a.Actor != "alice" || a.OnBehalfOf != "dave" || a.Resource != "principal:"+fixture.Dave ||
		a.Detail["mode"] != "read" || a.Detail["reason"] != reason {
		t.Fatalf("audit %+v", a)
	}
	me, err := alice.GetAuthenticatedUserWithResponse(ctx)
	want(t, "me", me, err, 200)
	if me.JSON200.Login != "dave" || me.JSON200.Impersonation == nil || me.JSON200.Impersonation.By != "alice" ||
		me.JSON200.Impersonation.Mode != client.ImpersonationRead || len(me.JSON200.EnterprisePermissions) == 0 {
		t.Fatalf("me %s", me.Body)
	}
	for _, p := range me.JSON200.EnterprisePermissions {
		if strings.Contains(p, "impersonation") || strings.HasSuffix(p, ".write") {
			t.Fatalf("an admin's permission while impersonating: %s", me.Body)
		}
	}
	if r, err := alice.GetRepositoryWithResponse(ctx, "acme", "widgets"); err != nil || r.StatusCode() != 404 {
		t.Fatalf("alice as dave reads widgets: %v %d", err, r.StatusCode())
	}
	if r, err := alice.GetRepositoryWithResponse(ctx, "acme", "site"); err != nil || r.StatusCode() != 200 {
		t.Fatalf("alice as dave reads site: %v %d", err, r.StatusCode())
	}
	// Read-only: no write, even one dave may make.
	ci, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "As dave"})
	want(t, "a write while read-only", ci, err, 403)
	if code(t, ci.Body) != "impersonation_read_only" {
		t.Fatalf("refused %s", ci.Body)
	}
	// Never his tokens, sessions, keys or security page.
	tl, err := alice.ListUserTokensWithResponse(ctx)
	want(t, "his tokens", tl, err, 403)
	sl, err := alice.ListUserSessionsWithResponse(ctx)
	want(t, "his sessions", sl, err, 403)
	ks, err := alice.ListSSHKeysWithResponse(ctx)
	want(t, "his keys", ks, err, 403)
	ms, err := alice.GetMySecurityWithResponse(ctx)
	want(t, "his security page", ms, err, 403)
	// Nor the enterprise's administration.
	li, err := alice.ListImpersonationsWithResponse(ctx, "acme", nil)
	want(t, "impersonations while impersonating", li, err, 403)

	// dave is told, on his security page and by email, and doesn't see
	// the impersonation among his sessions.
	ds, err := dave.GetMySecurityWithResponse(ctx)
	want(t, "dave's security", ds, err, 200)
	n := ds.JSON200.Notices
	if len(n) != 1 || n[0].Reason != "impersonation" || n[0].Impersonation == nil || n[0].Impersonation.By != "alice" ||
		n[0].Impersonation.Reason != reason || n[0].Impersonation.Mode != client.ImpersonationRead {
		t.Fatalf("notices %s", ds.Body)
	}
	dl, err := dave.ListUserSessionsWithResponse(ctx)
	want(t, "dave's sessions", dl, err, 200)
	if len(dl.JSON200.Items) != 1 || !dl.JSON200.Items[0].Current {
		t.Fatalf("dave's sessions %s", dl.Body)
	}
	if m := h.sent(0); len(m) != 1 || m[0].To != "dave@example.com" || !strings.Contains(m[0].Subject, "alice is viewing Hagane as you") {
		t.Fatalf("mailed %+v", m)
	}

	// The enterprise's list; alice's token still works as alice.
	all, err := h.as(fixture.TokenAlice).ListImpersonationsWithResponse(ctx, "acme", &client.ListImpersonationsParams{Active: ptr(true)})
	want(t, "list", all, err, 200)
	if len(all.JSON200.Items) != 1 || all.JSON200.Items[0].Id != im.Id {
		t.Fatalf("listed %s", all.Body)
	}

	// Ending it is back to alice.
	e, err := alice.EndMyImpersonationWithResponse(ctx)
	want(t, "end", e, err, 200)
	if e.JSON200.Active || e.JSON200.EndedBy == nil || *e.JSON200.EndedBy != "alice" {
		t.Fatalf("ended %s", e.Body)
	}
	if a := h.srv.Last(t); a.Event != "impersonation.ended" || a.Actor != "alice" || a.OnBehalfOf != "dave" || a.Detail["impersonation"] != im.Id.String() {
		t.Fatalf("audit %+v", a)
	}
	me, err = alice.GetAuthenticatedUserWithResponse(ctx)
	want(t, "me after", me, err, 200)
	if me.JSON200.Login != "alice" || me.JSON200.Impersonation != nil {
		t.Fatalf("me after %s", me.Body)
	}
	e, err = alice.EndMyImpersonationWithResponse(ctx)
	want(t, "end again", e, err, 404)

	// Acting: writes are dave's, audited as alice for dave; his tokens
	// stay out of reach.
	act := client.ImpersonationAct
	im = start(alice, client.StartImpersonation{Login: "dave", Reason: reason, Mode: &act, Minutes: ptr(10)}, 201).JSON201
	ci, err = alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "As dave"})
	want(t, "a write while acting", ci, err, 201)
	if ci.JSON201.Author.Login != "dave" {
		t.Fatalf("authored %s", ci.Body)
	}
	if a := h.srv.Last(t); a.Event != "issue.created" || a.Actor != "alice" || a.OnBehalfOf != "dave" || a.Detail["impersonation"] != im.Id.String() {
		t.Fatalf("audit %+v", a)
	}
	tl, err = alice.ListUserTokensWithResponse(ctx)
	want(t, "his tokens while acting", tl, err, 403)
	ct, err := alice.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "mine now"})
	want(t, "a token for him", ct, err, 403)

	// It ends on time.
	h.srv.Advance(11 * time.Minute)
	me, err = alice.GetAuthenticatedUserWithResponse(ctx)
	want(t, "me when it's over", me, err, 200)
	if me.JSON200.Login != "alice" {
		t.Fatalf("me when it's over %s", me.Body)
	}

	// Another admin ends one; an admin isn't impersonated.
	h.exec(`INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
		SELECT $1, $2, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner'`,
		fixture.EnterpriseAcme, fixture.Bob)
	start(alice, client.StartImpersonation{Login: "bob", Reason: reason}, 409)
	im = start(alice, ok, 201).JSON201
	en, err := h.as(fixture.TokenBob).EndEnterpriseImpersonationWithResponse(ctx, "acme", im.Id)
	want(t, "bob ends alice's", en, err, 200)
	if en.JSON200.Active || en.JSON200.EndedBy == nil || *en.JSON200.EndedBy != "bob" {
		t.Fatalf("ended %s", en.Body)
	}
	me, err = alice.GetAuthenticatedUserWithResponse(ctx)
	want(t, "me when bob ended it", me, err, 200)
	if me.JSON200.Login != "alice" {
		t.Fatalf("me when bob ended it %s", me.Body)
	}
	// dave, who can't read them, doesn't end one.
	en, err = h.as(fixture.TokenDave).EndEnterpriseImpersonationWithResponse(ctx, "acme", im.Id)
	want(t, "dave ends one", en, err, 403)
}
