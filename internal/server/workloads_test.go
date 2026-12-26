package server_test

import (
	"crypto/sha256"
	"slices"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestBots(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)

	trust(t, h, "acme.example", newSigner(t, "k1"))
	nb := client.CreateBot{Login: "ci-bot", DisplayName: ptr("CI"), SpiffeId: ptr("spiffe://acme.example/ci")}
	r, err := bob.CreateBotWithResponse(ctx, "acme", nb)
	want(t, "a member creates a bot", r, err, 403)
	r, err = h.as(fixture.TokenAgentBob).CreateBotWithResponse(ctx, "acme", nb)
	want(t, "an agent creates a bot", r, err, 403)
	r, err = alice.CreateBotWithResponse(ctx, "acme", nb)
	want(t, "the owner creates a bot", r, err, 201)
	if r.JSON201.Login != "ci-bot" || r.JSON201.Org == nil || *r.JSON201.Org != "acme" || r.JSON201.SpiffeId == nil || *r.JSON201.SpiffeId != "spiffe://acme.example/ci" {
		t.Fatalf("bot %+v", r.JSON201)
	}
	if a := h.srv.Last(t); a.Event != "bot.created" {
		t.Fatalf("audit %+v", a)
	}
	al, err := alice.ListOrgAuditLogWithResponse(ctx, "acme", &client.ListOrgAuditLogParams{Event: ptr("bot.")})
	want(t, "the org's bot records", al, err, 200)
	if len(al.JSON200.Items) != 1 || al.JSON200.Items[0].Detail["login"] != "ci-bot" {
		t.Fatalf("records %+v", al.JSON200.Items)
	}
	for _, c := range []struct {
		what string
		body client.CreateBot
		code int
	}{
		{"a taken login", client.CreateBot{Login: "Bob"}, 409},
		{"an org's login", client.CreateBot{Login: "acme"}, 409},
		{"a taken SPIFFE ID", client.CreateBot{Login: "other", SpiffeId: ptr("spiffe://acme.example/ci")}, 409},
		{"a bad SPIFFE ID", client.CreateBot{Login: "other", SpiffeId: ptr("spiffe://ACME/")}, 400},
	} {
		r, err := alice.CreateBotWithResponse(ctx, "acme", c.body)
		want(t, c.what, r, err, c.code)
	}

	// It is a member, and members see it.
	m, err := bob.GetOrgMemberWithResponse(ctx, "acme", "ci-bot")
	want(t, "the bot as a member", m, err, 200)
	l, err := h.as(fixture.TokenDave).ListBotsWithResponse(ctx, "acme", nil)
	want(t, "a member lists bots", l, err, 200)
	if len(l.JSON200.Items) != 1 {
		t.Fatalf("bots %+v", l.JSON200.Items)
	}
	g, err := h.as(fixture.TokenCarol).GetBotWithResponse(ctx, "acme", "ci-bot")
	want(t, "another enterprise's user", g, err, 403)

	u, err := alice.UpdateBotWithResponse(ctx, "acme", "ci-bot", client.UpdateBot{SpiffeId: ptr(""), Description: ptr("builds")})
	want(t, "unbind it", u, err, 200)
	if u.JSON200.SpiffeId != nil || u.JSON200.Description != "builds" {
		t.Fatalf("bot %+v", u.JSON200)
	}

	// Its tokens expire, and work as it.
	tr, err := alice.CreateBotTokenWithResponse(ctx, "acme", "ci-bot", client.CreateWorkloadToken{ExpiresIn: ptr(31 * 24 * 3600)})
	want(t, "a token past 30 days", tr, err, 400)
	tr, err = alice.CreateBotTokenWithResponse(ctx, "acme", "ci-bot", client.CreateWorkloadToken{Scopes: ptr([]string{"nope"})})
	want(t, "an unknown scope", tr, err, 400)
	tr, err = bob.CreateBotTokenWithResponse(ctx, "acme", "ci-bot", client.CreateWorkloadToken{})
	want(t, "a member mints a token", tr, err, 403)
	tr, err = alice.CreateBotTokenWithResponse(ctx, "acme", "ci-bot", client.CreateWorkloadToken{Name: ptr("ci")})
	want(t, "mint a token", tr, err, 201)
	if d := tr.JSON201.ExpiresAt.Sub(fixture.Now); d != 24*time.Hour || tr.JSON201.Permissions != nil {
		t.Fatalf("token %+v", tr.JSON201)
	}
	tok := tr.JSON201.Token
	if a := h.srv.Last(t); a.Event != "bot.token.created" {
		t.Fatalf("audit %+v", a)
	}
	me, err := h.as(tok).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "the bot reads the org", me, err, 200)
	rr, err := h.as(tok).GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "the bot reads a private repo it has no role on", rr, err, 404)

	// A narrowed caller mints only narrower tokens.
	nr, err := h.as(fixture.TokenAliceWidgetsOnly).CreateBotTokenWithResponse(ctx, "acme", "ci-bot", client.CreateWorkloadToken{})
	want(t, "a token without org:bots mints", nr, err, 403)
	sum := sha256.Sum256([]byte("tok-alice-bots"))
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash, permissions, repo_ids)
		VALUES ($1, 'token', $2, '{org.bots.read,org.bots.write,repo.contents.read}', $3)`, fixture.Alice, sum[:], []string{fixture.RepoWidgets}); err != nil {
		t.Fatal(err)
	}
	nr, err = h.as("tok-alice-bots").CreateBotTokenWithResponse(ctx, "acme", "ci-bot",
		client.CreateWorkloadToken{Repositories: ptr([]string{"site"})})
	want(t, "a narrowed caller mints for a repo outside it", nr, err, 400)
	nr, err = h.as("tok-alice-bots").CreateBotTokenWithResponse(ctx, "acme", "ci-bot",
		client.CreateWorkloadToken{Scopes: ptr([]string{"org:teams"})})
	want(t, "a narrowed caller mints scopes outside it", nr, err, 400)
	nr, err = h.as("tok-alice-bots").CreateBotTokenWithResponse(ctx, "acme", "ci-bot",
		client.CreateWorkloadToken{Scopes: ptr([]string{"org:bots", "repo:read"}), Repositories: ptr([]string{"widgets"})})
	want(t, "a narrowed caller mints", nr, err, 201)
	if p, rs := nr.JSON201.Permissions, nr.JSON201.Repositories; p == nil || !slices.Equal(*p, []string{"org.bots.read", "org.bots.write", "repo.contents.read"}) ||
		rs == nil || !slices.Equal(*rs, []string{"widgets"}) {
		t.Fatalf("narrowed token %+v", nr.JSON201)
	}
	nr, err = h.as("tok-alice-bots").CreateBotTokenWithResponse(ctx, "acme", "ci-bot", client.CreateWorkloadToken{})
	want(t, "a narrowed caller mints, unnarrowed", nr, err, 201)
	if p, rs := nr.JSON201.Permissions, nr.JSON201.Repositories; p == nil || len(*p) != 3 || rs == nil || len(*rs) != 1 {
		t.Fatalf("inherited %+v", nr.JSON201)
	}

	lt, err := alice.ListBotTokensWithResponse(ctx, "acme", "ci-bot")
	want(t, "its tokens", lt, err, 200)
	rv, err := alice.RevokeBotTokenWithResponse(ctx, "acme", "ci-bot", tr.JSON201.Id)
	want(t, "revoke it", rv, err, 204)
	me, err = h.as(tok).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "the revoked token", me, err, 401)
	rv, err = alice.RevokeBotTokenWithResponse(ctx, "acme", "ci-bot", tr.JSON201.Id)
	want(t, "revoke it again", rv, err, 404)

	// Deleting it revokes its tokens and takes its membership.
	tr, err = alice.CreateBotTokenWithResponse(ctx, "acme", "ci-bot", client.CreateWorkloadToken{})
	want(t, "another token", tr, err, 201)
	d, err := alice.DeleteBotWithResponse(ctx, "acme", "ci-bot")
	want(t, "delete the bot", d, err, 204)
	me, err = h.as(tr.JSON201.Token).GetOrgMemberWithResponse(ctx, "acme", "alice")
	want(t, "the deleted bot's token", me, err, 401)
	m, err = bob.GetOrgMemberWithResponse(ctx, "acme", "ci-bot")
	want(t, "the deleted bot as a member", m, err, 404)
	r, err = alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "ci-bot"})
	want(t, "its login again", r, err, 409)
}

func TestAgents(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)

	na := client.CreateAgent{Login: "bob-coder", Repositories: ptr([]client.AgentRepository{{Repository: "widgets", Role: "admin"}})}
	r, err := h.as(fixture.TokenAgentBob).CreateAgentWithResponse(ctx, "acme", na)
	want(t, "an agent creates an agent", r, err, 403)
	r, err = h.as(fixture.TokenCarol).CreateAgentWithResponse(ctx, "acme", na)
	want(t, "another enterprise's user", r, err, 403)
	r, err = bob.CreateAgentWithResponse(ctx, "acme", na)
	want(t, "bob creates an agent", r, err, 201)
	if a := r.JSON201; a.OnBehalfOf != "bob" || len(a.Repositories) != 1 || a.Repositories[0].Role != "admin" {
		t.Fatalf("agent %+v", a)
	}

	// Others see it; only bob and the org's owners manage it.
	l, err := dave.ListAgentsWithResponse(ctx, "acme", nil)
	want(t, "dave lists agents", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].Login != "bob-coder" {
		t.Fatalf("agents %+v", l.JSON200.Items)
	}
	u, err := dave.UpdateAgentWithResponse(ctx, "acme", "bob-coder", client.UpdateAgent{Description: ptr("mine now")})
	want(t, "dave changes bob's agent", u, err, 403)
	dt, err := dave.CreateAgentTokenWithResponse(ctx, "acme", "bob-coder", client.CreateWorkloadToken{})
	want(t, "dave mints a token for bob's agent", dt, err, 403)
	u, err = alice.UpdateAgentWithResponse(ctx, "acme", "bob-coder", client.UpdateAgent{Description: ptr("writes code")})
	want(t, "the owner changes it", u, err, 200)
	if u.JSON200.Description != "writes code" {
		t.Fatalf("agent %+v", u.JSON200)
	}

	// Its token: short-lived, and it acts for bob, capped by him.
	tr, err := bob.CreateAgentTokenWithResponse(ctx, "acme", "bob-coder", client.CreateWorkloadToken{ExpiresIn: ptr(8 * 24 * 3600)})
	want(t, "a token past 7 days", tr, err, 400)
	tr, err = bob.CreateAgentTokenWithResponse(ctx, "acme", "bob-coder", client.CreateWorkloadToken{})
	want(t, "bob mints a token", tr, err, 201)
	if d := tr.JSON201.ExpiresAt.Sub(fixture.Now); d != 8*time.Hour {
		t.Fatalf("token lives %s", d)
	}
	ag := h.as(tr.JSON201.Token)
	b, err := ag.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "by-agent", From: "main"})
	want(t, "the agent pushes, as bob may", b, err, 201)
	if a := h.srv.Last(t); a.Actor != "bob-coder" || a.OnBehalfOf != "bob" {
		t.Fatalf("audit %+v", a)
	}
	// It holds admin, but bob holds write: no more.
	del, err := ag.DeleteRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "the agent deletes the repo", del, err, 403)
	// Agents manage no agents, not even themselves.
	at, err := ag.CreateAgentTokenWithResponse(ctx, "acme", "bob-coder", client.CreateWorkloadToken{})
	want(t, "the agent mints its own token", at, err, 403)

	// Repo roles: only in its org, only repos its manager sees.
	sr, err := bob.SetAgentRepositoryWithResponse(ctx, "acme", "bob-coder", "site", client.SetAgentRepository{Role: "read"})
	want(t, "give it site", sr, err, 200)
	sr, err = bob.SetAgentRepositoryWithResponse(ctx, "acme", "bob-coder", "site", client.SetAgentRepository{Role: "nope"})
	want(t, "an unknown role", sr, err, 400)
	sr, err = dave.SetAgentRepositoryWithResponse(ctx, "acme", "bob-coder", "site", client.SetAgentRepository{Role: "admin"})
	want(t, "dave gives bob's agent a role", sr, err, 403)
	rm, err := bob.RemoveAgentRepositoryWithResponse(ctx, "acme", "bob-coder", "widgets")
	want(t, "take widgets away", rm, err, 204)
	b, err = ag.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "by-agent-2", From: "main"})
	want(t, "the agent pushes, without its role", b, err, 404)
	g, err := bob.GetAgentWithResponse(ctx, "acme", "bob-coder")
	want(t, "get it", g, err, 200)
	if rs := g.JSON200.Repositories; len(rs) != 1 || rs[0].Repository != "site" {
		t.Fatalf("repositories %+v", rs)
	}

	// Deleting it revokes its tokens.
	d, err := dave.DeleteAgentWithResponse(ctx, "acme", "bob-coder")
	want(t, "dave deletes it", d, err, 403)
	d, err = bob.DeleteAgentWithResponse(ctx, "acme", "bob-coder")
	want(t, "bob deletes it", d, err, 204)
	m, err := ag.GetOrgMemberWithResponse(ctx, "acme", "bob")
	want(t, "its token", m, err, 401)
	if a := h.srv.Last(t); a.Event != "agent.deleted" {
		t.Fatalf("audit %+v", a)
	}
}

// The fixture's agent token expires, as every agent token does, so its
// human lists it (a NULL expiry once failed the list with a 500).
func TestFixtureAgentToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET org_id = (SELECT id FROM orgs WHERE login = 'acme') WHERE id = $1`,
		fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	l, err := h.as(fixture.TokenBob).ListAgentTokensWithResponse(ctx, "acme", "agent-bob")
	want(t, "bob lists agent-bob's tokens", l, err, 200)
	if len(l.JSON200.Items) != 1 || !l.JSON200.Items[0].ExpiresAt.After(time.Now().AddDate(5, 0, 0)) {
		t.Fatalf("tokens %+v", l.JSON200.Items)
	}
}
