package server_test

import (
	"context"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// policy is a PUT body: days 0 for no limit, scopes nil for any.
func policy(days int, scopes []string, workloads bool) client.SetTokenPolicy {
	p := client.SetTokenPolicy{MaxLifetimeDays: &days, BotsAndAgents: &workloads}
	restrict := scopes != nil
	p.RestrictScopes = &restrict
	if scopes != nil {
		p.AllowedScopes = &scopes
	}
	return p
}

// An org's token policy holds at once for every token, made before or
// after; the browser's session isn't a token, and isn't held to it.
func TestOrgTokenPolicy(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	alice, aliceUI, bob, bobRead := h.as(fixture.TokenAlice), h.ui(fixture.SessionAlice), h.as(fixture.TokenBob), h.as(fixture.TokenBobReadOnly)

	if r, _ := h.as(fixture.TokenDave).SetOrgTokenPolicyWithResponse(ctx, "acme", policy(1, nil, false)); r.StatusCode() == 200 {
		t.Fatal("dave, a member, set acme's token policy")
	}
	if r, _ := aliceUI.SetOrgTokenPolicyWithResponse(ctx, "acme", policy(400, nil, false)); r.StatusCode() != 400 {
		t.Fatalf("400 days: %d", r.StatusCode())
	}
	if r, _ := aliceUI.SetOrgTokenPolicyWithResponse(ctx, "acme", policy(0, []string{"no:such"}, false)); r.StatusCode() != 400 {
		t.Fatalf("an unknown scope: %d", r.StatusCode())
	}

	// A lifetime: the fixture's tokens never expire, so none meets it.
	r, err := aliceUI.SetOrgTokenPolicyWithResponse(ctx, "acme", policy(7, nil, true))
	if err != nil || r.StatusCode() != 200 || r.JSON200.MaxLifetimeDays != 7 || r.JSON200.Enterprise.MaxLifetimeDays != 0 {
		t.Fatalf("set: %v %d %s", err, r.StatusCode(), r.Body)
	}
	g, _ := alice.GetRepositoryWithResponse(ctx, "acme", "widgets")
	if g.StatusCode() != 403 || code(t, g.Body) != "token_policy" {
		t.Fatalf("alice's token without an expiry: %d %s", g.StatusCode(), g.Body)
	}
	if g, _ := aliceUI.GetRepositoryWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 200 {
		t.Fatalf("alice's session: %d", g.StatusCode())
	}
	// A public repo of the org is still anyone's.
	if g, _ := alice.GetRepositoryWithResponse(ctx, "acme", "site"); g.StatusCode() != 200 {
		t.Fatalf("a public repo with a refused token: %d %s", g.StatusCode(), g.Body)
	}
	// A week's token meets it; a month's doesn't, made before or after.
	week, month := 7*24*3600, 30*24*3600
	mk := func(life int, scopes *[]string) *client.ClientWithResponses {
		t.Helper()
		tr, err := aliceUI.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "t", ExpiresIn: &life, Scopes: scopes})
		if err != nil || tr.StatusCode() != 201 {
			t.Fatalf("token: %v %d %s", err, tr.StatusCode(), tr.Body)
		}
		return h.as(tr.JSON201.Token)
	}
	if g, _ := mk(week, nil).GetRepositoryWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 200 {
		t.Fatalf("a week's token: %d %s", g.StatusCode(), g.Body)
	}
	if g, _ := mk(month, nil).GetRepositoryWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 403 {
		t.Fatalf("a month's token: %d", g.StatusCode())
	}

	// A bot's token is made in the org, so one that can't meet it isn't made.
	if b, err := aliceUI.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "ci-bot"}); err != nil || b.StatusCode() != 201 {
		t.Fatalf("bot: %v %d %s", err, b.StatusCode(), b.Body)
	}
	ten := 10 * 24 * 3600
	tr, _ := aliceUI.CreateBotTokenWithResponse(ctx, "acme", "ci-bot", client.CreateWorkloadToken{ExpiresIn: &ten})
	if tr.StatusCode() != 400 || code(t, tr.Body) != "token_policy" {
		t.Fatalf("a bot's 10-day token under a 7-day policy: %d %s", tr.StatusCode(), tr.Body)
	}
	// Unless the org leaves bots and agents out.
	if r, _ := aliceUI.SetOrgTokenPolicyWithResponse(ctx, "acme", policy(7, nil, false)); r.StatusCode() != 200 {
		t.Fatalf("set: %d", r.StatusCode())
	}
	if tr, _ := aliceUI.CreateBotTokenWithResponse(ctx, "acme", "ci-bot", client.CreateWorkloadToken{ExpiresIn: &ten}); tr.StatusCode() != 201 {
		t.Fatalf("bots left out: %d %s", tr.StatusCode(), tr.Body)
	}

	// Scopes: full access breaks the policy; a token with only allowed
	// scopes meets it.
	if r, _ := aliceUI.SetOrgTokenPolicyWithResponse(ctx, "acme", policy(0, []string{"repo:read"}, true)); r.StatusCode() != 200 {
		t.Fatalf("set: %d", r.StatusCode())
	}
	if g, _ := bob.GetRepositoryWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 403 || code(t, g.Body) != "token_policy" {
		t.Fatalf("bob's full-access token: %d %s", g.StatusCode(), g.Body)
	}
	if g, _ := bobRead.GetRepositoryWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 200 {
		t.Fatalf("bob's repo:read token: %d %s", g.StatusCode(), g.Body)
	}
	if g, _ := mk(week, &[]string{"repo:read", "repo:write"}).GetRepositoryWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 403 {
		t.Fatalf("a token with repo:write too: %d", g.StatusCode())
	}

	// Owners see the policy; a member isn't shown it.
	if g, _ := h.ui(fixture.SessionBob).GetOrgTokenPolicyWithResponse(ctx, "acme"); g.StatusCode() == 200 {
		t.Fatalf("bob, a member, reads acme's policy: %s", g.Body)
	}
	// And no limit is none again.
	if r, _ := aliceUI.SetOrgTokenPolicyWithResponse(ctx, "acme", policy(0, nil, false)); r.StatusCode() != 200 {
		t.Fatalf("clear: %d", r.StatusCode())
	}
	if g, _ := bob.GetRepositoryWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 200 {
		t.Fatalf("bob after clearing: %d", g.StatusCode())
	}
	var audited bool
	for _, a := range h.srv.Audit(t) {
		audited = audited || (a.Event == "org.tokenpolicy.updated" && a.Actor == "alice")
	}
	if !audited {
		t.Error("the change isn't audited")
	}
}

// An enterprise's policy holds in every org of it, and over the
// enterprise's own operations; a person's token that couldn't meet it
// isn't made.
func TestEnterpriseTokenPolicy(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	alice, aliceUI := h.as(fixture.TokenAlice), h.ui(fixture.SessionAlice)
	if r, err := aliceUI.SetEnterpriseTokenPolicyWithResponse(ctx, "acme", policy(30, nil, true)); err != nil || r.StatusCode() != 200 {
		t.Fatalf("set: %v %d", err, r.StatusCode())
	}
	if g, _ := alice.GetRepositoryWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 403 || code(t, g.Body) != "token_policy" {
		t.Fatalf("an org of it: %d %s", g.StatusCode(), g.Body)
	}
	if g, _ := alice.GetEnterpriseIPAllowlistWithResponse(ctx, "acme"); g.StatusCode() != 403 || code(t, g.Body) != "token_policy" {
		t.Fatalf("the enterprise's own operation: %d %s", g.StatusCode(), g.Body)
	}
	if g, _ := aliceUI.GetOrgTokenPolicyWithResponse(ctx, "acme"); g.StatusCode() != 200 || g.JSON200.Enterprise.MaxLifetimeDays != 30 {
		t.Fatalf("the org shows its enterprise's: %d %s", g.StatusCode(), g.Body)
	}
	long := 60 * 24 * 3600
	tr, _ := aliceUI.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "long", ExpiresIn: &long})
	if tr.StatusCode() != 400 || code(t, tr.Body) != "token_policy" {
		t.Fatalf("a 60-day token under a 30-day enterprise: %d %s", tr.StatusCode(), tr.Body)
	}
	// Carol is another enterprise's, and held to none of it.
	if g, _ := h.as(fixture.TokenCarol).GetAuthenticatedUserWithResponse(ctx); g.StatusCode() != 200 {
		t.Fatalf("carol: %d", g.StatusCode())
	}
	if g, _ := h.as(fixture.TokenDave).SetEnterpriseTokenPolicyWithResponse(ctx, "acme", policy(0, nil, false)); g.StatusCode() == 200 {
		t.Fatal("dave set the enterprise's policy")
	}
}
