package server_test

import (
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server/servertest"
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

// forge-operator manages the enterprise's OAuth apps (Argo CD's, a
// trusted one) as its bot: with the token `hagane operator-token` mints,
// and with its JWT-SVID once bound, both carrying no scopes (all an
// enterprise owner may), and while the enterprise requires passkeys
// (x-passkey-service: allow). An org's bot made an owner is still asked
// for a passkey; an enterprise bot that isn't an owner is refused.
func TestOperatorOAuthApps(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	k1 := newSigner(t, "k1")
	b := bundleOf(t, k1)
	td, err := alice.CreateTrustDomainWithResponse(ctx, "acme", client.CreateTrustDomain{Name: "acme.example", Bundle: &b})
	want(t, "trust a domain", td, err, 201)
	ob, err := alice.CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "org-ci"})
	want(t, "an org's bot", ob, err, 201)
	ot, err := alice.CreateBotTokenWithResponse(ctx, "acme", "org-ci", client.CreateWorkloadToken{})
	want(t, "its token", ot, err, 201)
	h.super(`INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
		SELECT $1, p.id, r.id FROM principals p, roles r WHERE p.login = 'org-ci'
		AND r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner'`, fixture.EnterpriseAcme)

	op, err := store.MintOperatorToken(ctx, h.srv.DB.Super, "acme", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	ci, err := h.as(op).CreateEnterpriseBotWithResponse(ctx, "acme", client.CreateBot{Login: "ci"})
	want(t, "an enterprise bot", ci, err, 201)
	ct, err := h.as(op).CreateEnterpriseBotTokenWithResponse(ctx, "acme", "ci", client.CreateWorkloadToken{})
	want(t, "its token", ct, err, 201)
	// Bound as forge-operator binds itself: the ID alone, no scopes.
	const id = "spiffe://acme.example/forge-operator/hagane/forge/hagane"
	u, err := h.as(op).UpdateEnterpriseBotWithResponse(ctx, "acme", store.OperatorLogin, client.UpdateBot{SpiffeId: ptr(id)})
	want(t, "bind the operator's bot", u, err, 200)
	if u.JSON200.SpiffePermissions != nil {
		t.Fatalf("the operator's SVIDs are narrowed to %v", *u.JSON200.SpiffePermissions)
	}

	h.session(fixture.Alice, "s-alice", 2*time.Hour)
	pa := h.pk("s-alice")
	key := newSoftKey(t)
	pa.register(key, "key", nil)
	pa.passkeyed("require", 200, key, "PATCH", "/enterprises/acme/passkey-policy", map[string]any{"mode": "required"})

	svid := k1.svid(t, id, servertest.SPIFFEAudience, fixture.Now.Add(5*time.Minute))
	type call struct {
		method, path string
		body         any
		status       int
	}
	for n, who := range []string{"token", "SVID"} {
		tok := map[string]string{"token": op, "SVID": svid}[who]
		st, out := h.token(tok, "POST", "/enterprises/acme/oauth-apps", map[string]any{"name": "Argo CD " + who, "trusted": true,
			"redirect_uris": []string{"https://argocd.example/auth/callback", "http://localhost:8085/auth/callback"}})
		if st != 201 || out["client_secret"] == "" || out["trusted"] != true || out["confidential"] != true {
			t.Fatalf("the operator's %s: create: %d %v", who, st, out)
		}
		cid, _ := out["client_id"].(string)
		app := "/enterprises/acme/oauth-apps/" + cid
		calls := []call{
			{"GET", "/enterprises/acme/oauth-apps", nil, 200},
			{"POST", "/enterprises/acme/oauth-apps", map[string]any{"name": "Argo CD " + who,
				"redirect_uris": []string{"https://argocd.example/auth/callback"}}, 409}, // forge-operator adopts by name
			{"GET", app, nil, 200},
			{"PATCH", app, map[string]any{"name": "Argo CD " + who}, 200},
			{"POST", app + "/secret", nil, 200},
		}
		for _, c := range calls {
			if st, out := h.token(tok, c.method, c.path, c.body); st != c.status {
				t.Errorf("the operator's %s: %s %s: %d %v", who, c.method, c.path, st, out)
			}
		}
		if n == 0 {
			for _, c := range append(calls, call{"DELETE", app, nil, 204}) {
				if c.method == "GET" || c.method == "DELETE" {
					continue // not passkey-gated
				}
				st, out := h.token(ot.JSON201.Token, c.method, c.path, c.body)
				if st != 403 || out["code"] != "passkey_required" {
					t.Errorf("an org's bot that owns the enterprise: %s %s: %d %v", c.method, c.path, st, out)
				}
			}
			for _, c := range append(calls, call{"DELETE", app, nil, 204}) {
				if st, out := h.token(ct.JSON201.Token, c.method, c.path, c.body); st != 403 {
					t.Errorf("an enterprise bot that isn't an owner: %s %s: %d %v", c.method, c.path, st, out)
				}
			}
		}
		if st, out := h.token(tok, "DELETE", app, nil); st != 204 {
			t.Errorf("the operator's %s: delete: %d %v", who, st, out)
		}
		if st, _ := h.token(tok, "GET", app, nil); st != 404 {
			t.Errorf("the operator's %s: a deleted app: %d", who, st)
		}
	}
}
