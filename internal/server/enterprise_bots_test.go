package server_test

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestEnterpriseBots(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	trust(t, h, "acme.example", newSigner(t, "k1"))
	nb := client.CreateBot{Login: "scanner", SpiffeId: ptr("spiffe://acme.example/scanner")}
	r, err := bob.CreateEnterpriseBotWithResponse(ctx, "acme", nb)
	want(t, "a member creates an enterprise bot", r, err, 403)
	r, err = h.as(fixture.TokenAgentBob).CreateEnterpriseBotWithResponse(ctx, "acme", nb)
	want(t, "an agent does", r, err, 403)
	r, err = alice.CreateEnterpriseBotWithResponse(ctx, "acme", client.CreateBot{Login: "x", SpiffeId: ptr("spiffe://elsewhere.example/x")})
	want(t, "an untrusted SPIFFE ID", r, err, 400)
	r, err = alice.CreateEnterpriseBotWithResponse(ctx, "acme", nb)
	want(t, "the enterprise owner does", r, err, 201)
	if r.JSON201.Org != nil || (r.JSON201.MemberOf != nil && len(*r.JSON201.MemberOf) != 0) {
		t.Fatalf("bot %+v", r.JSON201)
	}
	if a := h.srv.Last(t); a.Event != "bot.created" || a.Operation != "createEnterpriseBot" {
		t.Fatalf("audit %+v", a)
	}
	r, err = alice.CreateEnterpriseBotWithResponse(ctx, "acme", client.CreateBot{Login: "acme"})
	want(t, "an org's login", r, err, 409)

	// The org's bot endpoints don't reach it, nor it theirs.
	g, err := alice.GetBotWithResponse(ctx, "acme", "scanner")
	want(t, "as the org's bot", g, err, 404)
	d, err := alice.DeleteBotWithResponse(ctx, "acme", "scanner")
	want(t, "deleted as the org's bot", d, err, 404)
	l, err := h.as(fixture.TokenDave).ListEnterpriseBotsWithResponse(ctx, "acme", nil)
	want(t, "a member lists the enterprise's bots", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].Login != "scanner" {
		t.Fatalf("bots %+v", l.JSON200.Items)
	}
	eg, err := h.as(fixture.TokenCarol).GetEnterpriseBotWithResponse(ctx, "acme", "scanner")
	want(t, "another enterprise's user", eg, err, 404)

	// Tokens: narrowed by org/name.
	tr, err := bob.CreateEnterpriseBotTokenWithResponse(ctx, "acme", "scanner", client.CreateWorkloadToken{})
	want(t, "a member mints a token", tr, err, 403)
	tr, err = alice.CreateEnterpriseBotTokenWithResponse(ctx, "acme", "scanner", client.CreateWorkloadToken{Repositories: &[]string{"widgets"}})
	want(t, "a repository without its org", tr, err, 400)
	tr, err = alice.CreateEnterpriseBotTokenWithResponse(ctx, "acme", "scanner", client.CreateWorkloadToken{Repositories: &[]string{"acme/nope"}})
	want(t, "a repository that isn't there", tr, err, 400)
	tr, err = alice.CreateEnterpriseBotTokenWithResponse(ctx, "acme", "scanner", client.CreateWorkloadToken{Name: ptr("scan"),
		Repositories: &[]string{"acme/widgets"}})
	want(t, "mint a token", tr, err, 201)
	if tr.JSON201.Repositories == nil || !slices.Equal(*tr.JSON201.Repositories, []string{"acme/widgets"}) {
		t.Fatalf("token %+v", tr.JSON201)
	}
	tok := tr.JSON201.Token
	tl, err := alice.ListEnterpriseBotTokensWithResponse(ctx, "acme", "scanner")
	want(t, "its tokens", tl, err, 200)
	if len(tl.JSON200.Items) != 1 || tl.JSON200.Items[0].Repositories == nil || (*tl.JSON200.Items[0].Repositories)[0] != "acme/widgets" {
		t.Fatalf("tokens %+v", tl.JSON200.Items)
	}

	// It's in no org until an org's owners add it.
	m, err := h.as(tok).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "the bot reads the org's members before joining", m, err, 403)
	sm, err := alice.SetOrgMemberWithResponse(ctx, "acme", "scanner", client.SetOrgMember{Role: ptr("member")})
	want(t, "the org's owner adds it", sm, err, 200)
	m, err = h.as(tok).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "and then it can", m, err, 200)
	eg, err = alice.GetEnterpriseBotWithResponse(ctx, "acme", "scanner")
	want(t, "the bot", eg, err, 200)
	if eg.JSON200.MemberOf == nil || !slices.Equal(*eg.JSON200.MemberOf, []string{"acme"}) {
		t.Fatalf("bot %+v", eg.JSON200)
	}

	// Revoking and deleting.
	rv, err := bob.RevokeEnterpriseBotTokenWithResponse(ctx, "acme", "scanner", tr.JSON201.Id)
	want(t, "a member revokes its token", rv, err, 403)
	u, err := alice.UpdateEnterpriseBotWithResponse(ctx, "acme", "scanner", client.UpdateBot{Description: ptr("scans")})
	want(t, "change it", u, err, 200)
	if u.JSON200.Description != "scans" {
		t.Fatalf("bot %+v", u.JSON200)
	}
	dd, err := bob.DeleteEnterpriseBotWithResponse(ctx, "acme", "scanner")
	want(t, "a member deletes it", dd, err, 403)
	dd, err = alice.DeleteEnterpriseBotWithResponse(ctx, "acme", "scanner")
	want(t, "the owner deletes it", dd, err, 204)
	m, err = h.as(tok).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "its token after", m, err, 401)
}
