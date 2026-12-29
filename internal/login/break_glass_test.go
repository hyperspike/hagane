package login_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/localaccount"
	"github.com/hyperspike/hagane/internal/login"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/window/windowtest"
)

// TestBreakGlassOwners is LA3 whole: an install's local accounts gain an
// identity provider beside them, and owners' local accounts become
// break-glass: at most 3 (invitations, enrolment and making an owner
// refused past that), each sign-in told to every owner and raised as a
// signal, sessions of 8 hours at most, and meeting an org's single
// sign-on requirement.
func TestBreakGlassOwners(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var raised []signals.Signal
	h := newLocalHarness(t, func(o *login.Options) {
		o.Signal = func(_ context.Context, g signals.Signal) {
			mu.Lock()
			raised = append(raised, g)
			mu.Unlock()
		}
	})
	breakGlass := func() []signals.Signal {
		mu.Lock()
		defer mu.Unlock()
		var out []signals.Signal
		for _, g := range raised {
			if g.Class == signals.BreakGlass {
				out = append(out, g)
			}
		}
		return out
	}

	// Before the IdP: an owner, two members, and two owners invited.
	rootKey, beaKey, cyKey := newPasskey(t, h.base), newPasskey(t, h.base), newPasskey(t, h.base)
	if st, to := h.enrol(h.browser(), h.invite("acme", "root", true).URL, rootKey); st != 303 {
		t.Fatalf("root enrolling: %d %s", st, to)
	}
	cb := h.browser()
	for _, p := range []struct {
		login string
		key   *passkey
		b     *http.Client
	}{{"bea", beaKey, h.browser()}, {"cy", cyKey, cb}} {
		if st, to := h.enrol(p.b, h.invite("acme", p.login, false).URL, p.key); st != 303 {
			t.Fatalf("%s enrolling: %d %s", p.login, st, to)
		}
	}
	h.invite("acme", "late1", true)
	late2 := h.invite("acme", "late2", true)
	if n := len(breakGlass()); n != 0 {
		t.Errorf("%d break-glass signals without an IdP", n)
	}

	// The first IdP: local accounts are on, and people have them, so the
	// setting stays and every owner (alice, root) is told.
	if _, err := h.db.Super.Exec(ctx, `INSERT INTO identity_providers (enterprise_id, slug, kind, issuer, client_id, scopes)
		SELECT id, 'acme-sso', 'oidc', 'https://idp.example', 'hagane', '{openid}' FROM enterprises WHERE slug = 'acme'`); err != nil {
		t.Fatal(err)
	}
	if n := h.count(`SELECT count(*) FROM security_notices n JOIN principals p ON p.id = n.principal_id
		WHERE n.passkey_event = 'local_idp_added' AND n.subject_login = 'acme-sso' AND p.login IN ('alice', 'root')`); n != 2 {
		t.Errorf("owners told of the IdP: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM security_notices WHERE passkey_event = 'local_idp_added'`); n != 2 {
		t.Errorf("%d told of the IdP, want the 2 owners", n)
	}
	// Root's session from before is break-glass now: 8 hours at most.
	if n := h.count(`SELECT count(*) FROM credentials c JOIN principals p ON p.id = c.principal_id
		WHERE p.login = 'root' AND c.kind = 'session' AND c.expires_at > c.created_at + interval '8 hours'`); n != 0 {
		t.Errorf("%d of root's sessions outlast 8 hours", n)
	}
	ab := h.browser()
	ab.Jar.SetCookies(mustURL(h.ts.URL), []*http.Cookie{{Name: "__Host-session", Value: fixture.SessionAlice, Path: "/", Secure: true}})
	st, pol := h.api(ab, nil, "GET", "/enterprises/acme/local-account-policy", nil)
	if st != 200 || pol["local_accounts"] != "on" || pol["break_glass"] != true || pol["owner_accounts"] != float64(3) ||
		pol["max_owner_accounts"] != float64(3) {
		t.Fatalf("the policy beside an IdP: %d %v", st, pol)
	}

	// The cap: root, and late1 and late2 invited, are 3.
	rb := h.browser()
	if st, to := h.signIn(rb, "local", rootKey, false); st != 303 {
		t.Fatalf("root signing in: %d %s", st, to)
	}
	if st, out := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "o2", "owner": true}); st != 409 || out["code"] != "owner_cap" {
		t.Errorf("a 4th owner by the API: %d %v", st, out)
	}
	if _, err := localaccount.Invite(ctx, h.db.Super, h.base, "acme", "o2", true, false, h.clock.now()); err == nil || !strings.Contains(err.Error(), "break-glass") {
		t.Errorf("a 4th owner by the CLI: %v", err)
	}
	// A member is still invited, and an owner's own invitation replaced.
	if st, out := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "dee"}); st != 201 || out["owner"] != false {
		t.Errorf("a member beside the cap: %d %v", st, out)
	}
	st, out := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "late1", "owner": true})
	if st != 201 || out["owner"] != true {
		t.Fatalf("inviting late1 again: %d %v", st, out)
	}
	late1 := out["url"].(string)

	// Enrolling late1 is a break-glass sign-in: told to every owner, late1
	// among them, and raised.
	l1 := h.browser()
	if st, to := h.enrol(l1, late1, newPasskey(t, h.base)); st != 303 {
		t.Fatalf("late1 enrolling: %d %s", st, to)
	}
	if n := h.count(`SELECT count(*) FROM security_notices n JOIN principals p ON p.id = n.principal_id
		WHERE n.passkey_event = 'local_break_glass' AND n.actor_login = 'late1' AND p.login IN ('alice', 'root', 'late1')`); n != 3 {
		t.Errorf("owners told of late1's sign-in: %d", n)
	}
	// root's sign-in above was one too.
	if n := h.count(`SELECT count(*) FROM security_notices WHERE passkey_event = 'local_break_glass' AND actor_login = 'root'`); n != 2 {
		t.Errorf("owners told of root's sign-in: %d", n)
	}
	if g := breakGlass(); len(g) != 2 || g[1].Detail["login"] != "late1" || g[1].PrincipalKind != "user" || g[1].CredentialID == nil ||
		g[1].EnterpriseID == uuid.Nil || g[1].Outcome != signals.Allowed {
		t.Errorf("the break-glass signals: %+v", g)
	}

	// Making a 3rd local owner is allowed; enrolling a 4th isn't, nor
	// making one.
	if err := store.SetEnterpriseOwner(ctx, h.db.Super, "acme", "bea", true, h.clock.now()); err != nil {
		t.Fatalf("bea made an owner: %v", err)
	}
	if st, text := h.enrol(h.browser(), late2.URL, newPasskey(t, h.base)); st != 403 || !strings.Contains(text, "break-glass") {
		t.Errorf("enrolling a 4th owner: %d %s", st, text)
	}
	if err := store.SetEnterpriseOwner(ctx, h.db.Super, "acme", "cy", true, h.clock.now()); err == nil || !strings.Contains(err.Error(), "at most 3") {
		t.Errorf("cy made a 4th local owner: %v", err)
	}
	if n := h.count(`SELECT count(*) FROM principals WHERE login = 'late2'`); n != 0 {
		t.Errorf("late2's account was made")
	}

	// owners: cy's session ends, and open members' invitations go.
	if st, _ := h.api(ab, nil, "PATCH", "/enterprises/acme/local-account-policy", map[string]any{"local_accounts": "owners"}); st != 200 {
		t.Fatalf("owners only")
	}
	if st, _ := h.api(cb, nil, "GET", "/user", nil); st != 401 {
		t.Errorf("cy's session with owners only: %d", st)
	}
	if n := h.count(`SELECT count(*) FROM local_invitations WHERE login = 'dee' AND revoked_at IS NULL`); n != 0 {
		t.Errorf("dee's invitation is open with owners only")
	}

	// A break-glass session: 8 hours, however it is changed.
	h.clock.advance(time.Hour)
	rb2 := h.browser()
	if st, to := h.signIn(rb2, "local", rootKey, false); st != 303 {
		t.Fatalf("root signing in again: %d %s", st, to)
	}
	var cred, rootID uuid.UUID
	var created, expires time.Time
	if err := h.db.Super.QueryRow(ctx, `SELECT c.id, c.principal_id, c.created_at, c.expires_at FROM credentials c
		JOIN principals p ON p.id = c.principal_id WHERE p.login = 'root' AND c.kind = 'session' ORDER BY c.created_at DESC LIMIT 1`).
		Scan(&cred, &rootID, &created, &expires); err != nil {
		t.Fatal(err)
	}
	if d := expires.Sub(created); d != localaccount.BreakGlassSession {
		t.Errorf("a break-glass session lasts %s", d)
	}
	if _, err := h.db.Super.Exec(ctx, `UPDATE credentials SET expires_at = expires_at + interval '1 day' WHERE id = $1`, cred); err != nil {
		t.Fatal(err)
	}
	if n := h.count(`SELECT count(*) FROM credentials WHERE id = $1 AND expires_at = created_at + interval '8 hours'`, cred); n != 1 {
		t.Errorf("a break-glass session was extended")
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'auth.login' AND actor_login = 'root' AND detail->>'break_glass' = 'true'`); n != 2 {
		t.Errorf("break-glass sign-ins audited as such: %d", n)
	}
	if st, _ := h.api(rb2, nil, "GET", "/user", nil); st != 200 {
		t.Errorf("root's break-glass session: %d", st)
	}
	h.clock.advance(localaccount.BreakGlassSession + time.Minute)
	if st, _ := h.api(rb2, nil, "GET", "/user", nil); st != 401 {
		t.Errorf("root's break-glass session after 8 hours: %d", st)
	}
	h.clock.advance(-localaccount.BreakGlassSession - time.Minute)

	// An org that requires the IdP: a break-glass session meets it, as an
	// IdP's would; a session from elsewhere doesn't.
	if _, err := h.db.Super.Exec(ctx, `UPDATE orgs SET sso_provider_id = (SELECT id FROM identity_providers WHERE slug = 'acme-sso')
		WHERE login = 'acme'`); err != nil {
		t.Fatal(err)
	}
	sso := func(principal, credential string) bool {
		t.Helper()
		var ok bool
		if err := h.db.Super.QueryRow(ctx, `SELECT hagane_sso_satisfied(p.id, c.id, o.id) FROM principals p
			JOIN credentials c ON c.principal_id = p.id, orgs o
			WHERE p.login = $1 AND c.id::text = $2 AND o.login = 'acme'`, principal, credential).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !sso("root", cred.String()) {
		t.Errorf("a break-glass session doesn't meet the org's single sign-on")
	}
	var aliceCred string
	if err := h.db.Super.QueryRow(ctx, `SELECT c.id::text FROM credentials c JOIN principals p ON p.id = c.principal_id
		WHERE p.login = 'alice' AND c.kind = 'session' LIMIT 1`).Scan(&aliceCred); err != nil {
		t.Fatal(err)
	}
	if sso("alice", aliceCred) {
		t.Errorf("a session of no provider meets the org's single sign-on")
	}
}

// TestBreakGlassFirstIdP: an enterprise with no local accounts that gains
// an IdP has local accounts for its owners only, and nobody is told; an
// owner invites a break-glass owner by the API.
func TestBreakGlassFirstIdP(t *testing.T) {
	t.Parallel()
	h := newLocalHarness(t, nil)
	if _, err := h.db.Super.Exec(ctx, `INSERT INTO identity_providers (enterprise_id, slug, kind, issuer, client_id, scopes)
		SELECT id, 'acme-sso', 'oidc', 'https://idp.example', 'hagane', '{openid}' FROM enterprises WHERE slug = 'acme'`); err != nil {
		t.Fatal(err)
	}
	if n := h.count(`SELECT count(*) FROM enterprises WHERE slug = 'acme' AND local_accounts = 'owners'`); n != 1 {
		t.Errorf("acme's local accounts aren't owners only")
	}
	if n := h.count(`SELECT count(*) FROM security_notices WHERE passkey_event = 'local_idp_added'`); n != 0 {
		t.Errorf("%d told of an IdP with no local accounts", n)
	}
	// A second IdP changes nothing.
	if _, err := h.db.Super.Exec(ctx, `UPDATE enterprises SET local_accounts = 'on' WHERE slug = 'acme'`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Super.Exec(ctx, `INSERT INTO identity_providers (enterprise_id, slug, kind, issuer, client_id, scopes)
		SELECT id, 'acme-sso2', 'oidc', 'https://idp2.example', 'hagane', '{openid}' FROM enterprises WHERE slug = 'acme'`); err != nil {
		t.Fatal(err)
	}
	if n := h.count(`SELECT count(*) FROM enterprises WHERE slug = 'acme' AND local_accounts = 'on'`); n != 1 {
		t.Errorf("a second IdP changed the setting")
	}

	// Alice, an owner, invites a break-glass owner by the API.
	ab := h.browser()
	ab.Jar.SetCookies(mustURL(h.ts.URL), []*http.Cookie{{Name: "__Host-session", Value: fixture.SessionAlice, Path: "/", Secure: true}})
	if st, out := h.api(ab, nil, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "ann-local", "owner": true}); st != 201 || out["owner"] != true {
		t.Fatalf("alice inviting an owner: %d %v", st, out)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'localaccount.invited' AND actor_login = 'alice' AND detail->>'owner' = 'true'`); n != 1 {
		t.Errorf("the owner's invitation audited %d times", n)
	}
}

// TestBreakGlassDuringMaintenance: a break-glass sign-in during a window
// is raised then; its owners are told when the window's session is
// written to Postgres.
func TestBreakGlassDuringMaintenance(t *testing.T) {
	t.Parallel()
	maint := maintenance.Fixed(maintenance.State{})
	var mu sync.Mutex
	var raised []signals.Signal
	h := newLocalHarness(t, func(o *login.Options) {
		win, _ := windowtest.Start(t)
		o.Window = win
		o.Refusing = func() (string, bool) {
			st := maint.State()
			return st.Message(), st.Mode == maintenance.ReadOnly
		}
		o.Signal = func(_ context.Context, g signals.Signal) {
			mu.Lock()
			raised = append(raised, g)
			mu.Unlock()
		}
	})
	key := newPasskey(t, h.base)
	if st, to := h.enrol(h.browser(), h.invite("acme", "root", true).URL, key); st != 303 {
		t.Fatalf("enrolling: %d %s", st, to)
	}
	if _, err := h.db.Super.Exec(ctx, `INSERT INTO identity_providers (enterprise_id, slug, kind, issuer, client_id, scopes)
		SELECT id, 'acme-sso', 'oidc', 'https://idp.example', 'hagane', '{openid}' FROM enterprises WHERE slug = 'acme'`); err != nil {
		t.Fatal(err)
	}
	maint.Pin(maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromOperator, Reason: "pg upgrade"})
	if st, to := h.signIn(h.browser(), "local", key, false); st != 303 {
		t.Fatalf("signing in during the window: %d %s", st, to)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(raised) != 1 || raised[0].Class != signals.BreakGlass || raised[0].Detail["maintenance"] != true {
		t.Errorf("the signals: %+v", raised)
	}
	if n := h.count(`SELECT count(*) FROM security_notices WHERE passkey_event = 'local_break_glass'`); n != 0 {
		t.Errorf("%d notices written during the window", n)
	}
}
