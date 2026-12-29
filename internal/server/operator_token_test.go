package server_test

import (
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/store"
)

// The operator's token is an enterprise owner's: it makes orgs, their
// repos and teams, and enterprise bots, as forge-operator does. Minting
// again keeps the bot and its ownership, and lets the old token go.
func TestOperatorToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	at := time.Now().UTC()
	tok, err := store.MintOperatorToken(ctx, h.srv.DB.Super, "acme", at)
	if err != nil {
		t.Fatal(err)
	}
	op := h.as(tok)

	o, err := op.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "declared"})
	want(t, "an org", o, err, 201)
	r, err := op.CreateOrgRepositoryWithResponse(ctx, "declared", nil, client.CreateRepository{Name: "app"})
	want(t, "a repo", r, err, 201)
	tm, err := op.CreateTeamWithResponse(ctx, "declared", client.CreateTeam{Name: "devs"})
	want(t, "a team", tm, err, 201)
	b, err := op.CreateEnterpriseBotWithResponse(ctx, "acme", client.CreateBot{Login: "ci"})
	want(t, "an enterprise bot", b, err, 201)

	// Other bots still don't: an org's own, and an enterprise bot that
	// isn't an owner.
	alice := h.as(fixture.TokenAlice)
	ob, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "org-ci"})
	want(t, "an org's bot", ob, err, 201)
	ot, err := alice.CreateBotTokenWithResponse(ctx, "acme", "org-ci", client.CreateWorkloadToken{})
	want(t, "its token", ot, err, 201)
	no, err := h.as(ot.JSON201.Token).CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "by-org-bot"})
	want(t, "an org's bot makes an org", no, err, 403)
	et, err := op.CreateEnterpriseBotTokenWithResponse(ctx, "acme", "ci", client.CreateWorkloadToken{})
	want(t, "the enterprise bot's token", et, err, 201)
	no, err = h.as(et.JSON201.Token).CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "by-ci"})
	want(t, "an enterprise bot that isn't an owner makes an org", no, err, 403)

	var owners int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM enterprise_members em
		JOIN principals p ON p.id = em.principal_id JOIN roles r ON r.id = em.role_id
		WHERE em.enterprise_id = $1 AND p.login = $2 AND p.kind = 'bot' AND p.org_id IS NULL AND r.name = 'owner'`,
		fixture.EnterpriseAcme, store.OperatorLogin).Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if owners != 1 {
		t.Fatalf("forge-operator owns acme %d times", owners)
	}

	again, err := store.MintOperatorToken(ctx, h.srv.DB.Super, "acme", at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if again == tok {
		t.Fatal("the same token again")
	}
	var bots, live int
	var oldExpires time.Time
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(DISTINCT p.id), count(c.id),
			min(c.expires_at) FROM principals p JOIN credentials c ON c.principal_id = p.id
		WHERE p.enterprise_id = $1 AND p.login = $2`, fixture.EnterpriseAcme, store.OperatorLogin).Scan(&bots, &live, &oldExpires); err != nil {
		t.Fatal(err)
	}
	if bots != 1 || live != 2 {
		t.Fatalf("%d bots with %d tokens", bots, live)
	}
	if want := at.Add(time.Minute + store.OperatorTokenOverlap); oldExpires.After(want.Add(time.Second)) {
		t.Fatalf("the old token expires %v, after %v", oldExpires, want)
	}
	o2, err := h.as(again).CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "declared-two"})
	want(t, "an org with the new token", o2, err, 201)

	var audited int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE enterprise_id = $1 AND operation = 'cli'
		AND event IN ('bot.created', 'enterprise.owner.added', 'bot.token.created')`, fixture.EnterpriseAcme).Scan(&audited); err != nil {
		t.Fatal(err)
	}
	if audited != 4 { // the bot, its ownership once, two tokens
		t.Fatalf("%d audit records", audited)
	}

	if _, err := store.MintOperatorToken(ctx, h.srv.DB.Super, "nope", at); err == nil {
		t.Fatal("a token for an enterprise that doesn't exist")
	}
}
