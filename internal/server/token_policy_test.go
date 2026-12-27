package server_test

import (
	"context"
	"strings"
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
	t.Parallel()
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
	t.Parallel()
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

// An org that requires approval lets a person's token in once an owner
// approves it; the token asks the first time it's refused, or when it
// names the org. Bots' and agents' tokens need none.
func TestTokenApprovals(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	aliceUI, bob := h.ui(fixture.SessionAlice), h.as(fixture.TokenBob)
	yes := true
	p := policy(0, nil, false)
	p.RequireApproval = &yes
	if r, err := aliceUI.SetOrgTokenPolicyWithResponse(ctx, "acme", p); err != nil || r.StatusCode() != 200 || !r.JSON200.RequireApproval {
		t.Fatalf("set: %v %d %s", err, r.StatusCode(), r.Body)
	}
	g, _ := bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	if g.StatusCode() != 403 || code(t, g.Body) != "token_policy" || !strings.Contains(string(g.Body), "waiting") {
		t.Fatalf("bob's unapproved token: %d %s", g.StatusCode(), g.Body)
	}
	// Asking again makes no second request.
	bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	l, err := aliceUI.ListOrgTokenApprovalsWithResponse(ctx, "acme", &client.ListOrgTokenApprovalsParams{})
	if err != nil || l.StatusCode() != 200 || len(l.JSON200.Items) != 1 || l.JSON200.Items[0].Owner != "bob" || l.JSON200.Items[0].State != "pending" {
		t.Fatalf("requests: %v %d %s", err, l.StatusCode(), l.Body)
	}
	id := l.JSON200.Items[0].Id
	if r, _ := h.as(fixture.TokenDave).ListOrgTokenApprovalsWithResponse(ctx, "acme", &client.ListOrgTokenApprovalsParams{}); r.StatusCode() == 200 {
		t.Fatal("dave, a member, lists acme's requests")
	}
	// Agents' tokens are the org's own.
	if g, _ := h.as(fixture.TokenAgentBob).GetRepositoryWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 200 {
		t.Fatalf("agent-bob: %d %s", g.StatusCode(), g.Body)
	}

	if r, err := aliceUI.ApproveOrgTokenApprovalWithResponse(ctx, "acme", id, client.ApprovalDecision{}); err != nil || r.StatusCode() != 200 || r.JSON200.State != "approved" || (r.JSON200.DecidedBy == nil || *r.JSON200.DecidedBy != "alice") {
		t.Fatalf("approve: %v %d %s", err, r.StatusCode(), r.Body)
	}
	if g, _ := bob.GetRepositoryWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 200 {
		t.Fatalf("bob approved: %d %s", g.StatusCode(), g.Body)
	}
	if r, _ := aliceUI.DenyOrgTokenApprovalWithResponse(ctx, "acme", id, client.ApprovalDecision{}); r.StatusCode() != 409 {
		t.Fatalf("denying an approved request: %d", r.StatusCode())
	}
	why := "rotate it"
	if r, _ := aliceUI.RevokeOrgTokenApprovalWithResponse(ctx, "acme", id, client.ApprovalDecision{Reason: &why}); r.StatusCode() != 200 {
		t.Fatalf("revoke: %d %s", r.StatusCode(), r.Body)
	}
	if g, _ := bob.GetRepositoryWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 403 || !strings.Contains(string(g.Body), "revoked") {
		t.Fatalf("bob revoked: %d %s", g.StatusCode(), g.Body)
	}

	// A new token naming the org asks at once, and its owner sees how it stands.
	bobUI := h.ui(fixture.SessionBob)
	tr, err := bobUI.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "ci", Orgs: &[]string{"acme"}})
	if err != nil || tr.StatusCode() != 201 {
		t.Fatalf("token naming acme: %v %d %s", err, tr.StatusCode(), tr.Body)
	}
	if tr, _ := bobUI.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "x", Orgs: &[]string{"nope"}}); tr.StatusCode() != 400 {
		t.Fatalf("naming no org: %d", tr.StatusCode())
	}
	ls, _ := bobUI.ListUserTokensWithResponse(ctx)
	var seen bool
	for _, tok := range ls.JSON200.Items {
		if tok.Id == tr.JSON201.Id {
			seen = tok.Approvals != nil && len(*tok.Approvals) == 1 && (*tok.Approvals)[0].Org == "acme" && (*tok.Approvals)[0].State == "pending"
		}
	}
	if !seen {
		t.Fatalf("bob's token list doesn't show the request: %s", ls.Body)
	}

	// Leaving the org ends an approval there.
	l, _ = aliceUI.ListOrgTokenApprovalsWithResponse(ctx, "acme", &client.ListOrgTokenApprovalsParams{})
	for _, a := range l.JSON200.Items {
		if a.TokenId == tr.JSON201.Id {
			if r, _ := aliceUI.ApproveOrgTokenApprovalWithResponse(ctx, "acme", a.Id, client.ApprovalDecision{}); r.StatusCode() != 200 {
				t.Fatalf("approve the new one: %d", r.StatusCode())
			}
		}
	}
	if r, err := aliceUI.RemoveOrgMemberWithResponse(ctx, "acme", "bob"); err != nil || r.StatusCode() >= 300 {
		t.Fatalf("remove bob: %v %d %s", err, r.StatusCode(), r.Body)
	}
	l, _ = aliceUI.ListOrgTokenApprovalsWithResponse(ctx, "acme", &client.ListOrgTokenApprovalsParams{State: ptr(client.ListOrgTokenApprovalsParamsState("approved"))})
	if len(l.JSON200.Items) != 0 {
		t.Fatalf("approvals left after bob left: %s", l.Body)
	}
	var audited bool
	for _, a := range h.srv.Audit(t) {
		audited = audited || (a.Event == "token.approval.approved" && a.Actor == "alice")
	}
	if !audited {
		t.Error("the approval isn't audited")
	}
}

// TestTokenDecisionNotices (00246): an org owner's decision on a token's
// approval tells the token's owner in their inbox; asking makes nothing.
func TestTokenDecisionNotices(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	aliceUI, bobUI := h.ui(fixture.SessionAlice), h.ui(fixture.SessionBob)
	yes := true
	p := policy(0, nil, false)
	p.RequireApproval = &yes
	if r, err := aliceUI.SetOrgTokenPolicyWithResponse(ctx, "acme", p); err != nil || r.StatusCode() != 200 {
		t.Fatalf("set: %v %d %s", err, r.StatusCode(), r.Body)
	}
	tokens := func() []client.Notification {
		t.Helper()
		r, err := bobUI.ListNotificationsWithResponse(ctx, &client.ListNotificationsParams{})
		if err != nil || r.StatusCode() != 200 {
			t.Fatalf("bob's inbox: %v %d %s", err, r.StatusCode(), r.Body)
		}
		var out []client.Notification
		for _, n := range r.JSON200.Items {
			if n.AccessKind != nil && *n.AccessKind == client.AccessToken {
				out = append(out, n)
			}
		}
		return out
	}

	tr, err := bobUI.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "ci", Orgs: &[]string{"acme"}})
	if err != nil || tr.StatusCode() != 201 {
		t.Fatalf("token: %v %d %s", err, tr.StatusCode(), tr.Body)
	}
	if got := tokens(); len(got) != 0 {
		t.Fatalf("a request alone: %+v", got)
	}
	l, err := aliceUI.ListOrgTokenApprovalsWithResponse(ctx, "acme", &client.ListOrgTokenApprovalsParams{})
	if err != nil || l.StatusCode() != 200 {
		t.Fatalf("requests: %v %d", err, l.StatusCode())
	}
	var id = l.JSON200.Items[0].Id
	for _, it := range l.JSON200.Items {
		if it.Owner == "bob" && it.State == "pending" {
			id = it.Id
		}
	}
	why := "too broad"
	if r, _ := aliceUI.DenyOrgTokenApprovalWithResponse(ctx, "acme", id, client.ApprovalDecision{Reason: &why}); r.StatusCode() != 200 {
		t.Fatalf("deny: %d %s", r.StatusCode(), r.Body)
	}
	got := tokens()
	if len(got) != 1 || got[0].Event != "access.token.denied" || deref(got[0].AccessName) != "acme/ci" || got[0].Actor.Login != "alice" ||
		got[0].Reason != client.ReasonAccess || got[0].State != client.NotificationUnread {
		t.Fatalf("after a denial: %+v", got)
	}
	if r, _ := aliceUI.ApproveOrgTokenApprovalWithResponse(ctx, "acme", id, client.ApprovalDecision{}); r.StatusCode() != 200 {
		t.Fatalf("approve: %d %s", r.StatusCode(), r.Body)
	}
	if got := tokens(); len(got) != 1 || got[0].Event != "access.token.approved" {
		t.Fatalf("after approving, still one entry: %+v", got)
	}
	// Alice's decisions don't reach her own inbox.
	ar, _ := aliceUI.ListNotificationsWithResponse(ctx, &client.ListNotificationsParams{})
	for _, n := range ar.JSON200.Items {
		if n.AccessKind != nil && *n.AccessKind == client.AccessToken {
			t.Fatalf("alice told of her own decision: %+v", n)
		}
	}
}
