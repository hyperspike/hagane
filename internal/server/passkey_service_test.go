package server_test

import (
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/store"
)

// While the enterprise requires passkeys, a service account (an
// enterprise's own bot, here forge-operator's) may still invite a local
// account that won't be an owner (x-passkey-service: allow), two-person
// rule and all; its token can't invite an owner or reset an account, and
// neither a person's token nor an org's bot may do any of it.
func TestPasskeyServiceAccount(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.super(`UPDATE enterprises SET local_accounts = 'on' WHERE id = $1`, fixture.EnterpriseAcme)
	// An org's bot, made an enterprise owner: not a service account.
	ob, err := h.as(fixture.TokenAlice).CreateBotWithResponse(ctx, "acme", client.CreateBot{Login: "org-ci"})
	want(t, "an org's bot", ob, err, 201)
	ot, err := h.as(fixture.TokenAlice).CreateBotTokenWithResponse(ctx, "acme", "org-ci", client.CreateWorkloadToken{})
	want(t, "its token", ot, err, 201)
	h.super(`INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
		SELECT $1, p.id, r.id FROM principals p, roles r WHERE p.login = 'org-ci'
		AND r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner'`, fixture.EnterpriseAcme)
	h.session(fixture.Alice, "s-alice", 2*time.Hour)
	alice := h.pk("s-alice")
	key := newSoftKey(t)
	alice.register(key, "key", nil)
	alice.passkeyed("require", 200, key, "PATCH", "/enterprises/acme/passkey-policy", map[string]any{"mode": "required", "two_person": true})

	op, err := store.MintOperatorToken(ctx, h.srv.DB.Super, "acme", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if st, out := h.token(op, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "erin", "name": "Erin"}); st != 201 {
		t.Fatalf("the service account invites: %d %v", st, out)
	}
	a := h.srv.Last(t)
	if a.Event != "localaccount.invited" || a.Actor != store.OperatorLogin || a.ActorKind != "bot" ||
		a.Detail["passkey_exempt"] != "service_account" || a.ApprovalID != "" {
		t.Fatalf("audit %+v", a)
	}

	refused := func(what, tok, method, path string, body any) {
		t.Helper()
		st, out := h.token(tok, method, path, body)
		if pk, _ := out["passkey"].(map[string]any); st != 403 || out["code"] != "passkey_required" || pk["check_id"] != nil {
			t.Fatalf("%s: %d %v", what, st, out)
		}
	}
	refused("the service account invites an owner", op, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "olga", "owner": true})
	refused("the service account resets an account", op, "POST", "/enterprises/acme/local-accounts/erin/reset", nil)
	refused("the service account changes the policy", op, "PATCH", "/enterprises/acme/local-account-policy", map[string]any{"local_accounts": "off"})
	// Trusting a SPIFFE trust domain, and changing it (forge-operator's
	// spec.spiffe).
	b := bundleOf(t, newSigner(t, "k1"))
	if st, out := h.token(op, "POST", "/enterprises/acme/trust-domains", map[string]any{"name": "spire.example", "bundle": b}); st != 201 {
		t.Fatalf("the service account trusts a domain: %d %v", st, out)
	}
	if st, out := h.token(op, "PATCH", "/enterprises/acme/trust-domains/spire.example",
		map[string]any{"unbindable_prefixes": []string{"spiffe://spire.example/forge-operator/sandbox/"}}); st != 200 {
		t.Fatalf("the service account changes it: %d %v", st, out)
	}
	refused("a person's token trusts a domain", fixture.TokenAlice, "POST", "/enterprises/acme/trust-domains",
		map[string]any{"name": "other.example", "bundle": b})
	refused("a person's token invites", fixture.TokenAlice, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "fred"})

	// An org's bot isn't a service account, even an enterprise owner.
	refused("an org's bot invites", ot.JSON201.Token, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "gina"})

	// Nobody but erin was invited.
	var n int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM local_invitations WHERE enterprise_id = $1`,
		fixture.EnterpriseAcme).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d invitations (%v)", n, err)
	}
}
