package login_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/fixture"
)

// TestLocalAccountLifecycle is LA5: the People list, revoking an
// invitation, disabling, enabling and deleting an account, the inactivity
// notices, and a restore's replay of them.
func TestLocalAccountLifecycle(t *testing.T) {
	t.Parallel()
	h := newLocalHarness(t, nil)

	// Root, an owner, enrols; then invites bea, dan and eve, who enrol, and
	// carl, who doesn't.
	rootKey := newPasskey(t, h.base)
	rb := h.browser()
	if st, to := h.enrol(rb, h.invite("acme", "root", true).URL, rootKey); st != 303 {
		t.Fatalf("root enrolling: %d %s", st, to)
	}
	people := map[string]*passkey{}
	for _, login := range []string{"bea", "dan", "eve"} {
		st, out := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": login})
		if st != 201 {
			t.Fatalf("inviting %s: %d %v", login, st, out)
		}
		people[login] = newPasskey(t, h.base)
		if st, to := h.enrol(h.browser(), out["url"].(string), people[login]); st != 303 {
			t.Fatalf("%s enrolling: %d %s", login, st, to)
		}
	}
	if st, out := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "carl", "email": "carl@example.com"}); st != 201 {
		t.Fatalf("inviting carl: %d %v", st, out)
	}
	h.mail.Take()
	bb := h.browser()
	if st, to := h.signIn(bb, "local", people["bea"], false); st != 303 {
		t.Fatalf("bea signing in: %d %s", st, to)
	}

	// The People list.
	page := h.page(rb)
	if len(page.Accounts) != 4 || page.InactiveDays != 90 {
		t.Fatalf("the accounts: %+v", page)
	}
	root, bea := page.account("root"), page.account("bea")
	if root == nil || !root.Owner || root.Status != "active" || bea == nil || bea.Owner || bea.Status != "active" ||
		bea.Passkeys != 1 || len(bea.Credentials) != 1 || bea.Credentials[0] != "passkey" || bea.LastSignInAt == nil || bea.Inactive {
		t.Errorf("root %+v, bea %+v", root, bea)
	}
	if len(page.Invitations) != 1 || page.Invitations[0].Login != "carl" || page.Invitations[0].CreatedBy != "root" ||
		page.Invitations[0].Expired || page.Invitations[0].Email != "carl@example.com" {
		t.Fatalf("the open invitations: %+v", page.Invitations)
	}
	// Not a member's.
	if st, _ := h.api(bb, people["bea"], "GET", "/enterprises/acme/local-accounts", nil); st != 403 && st != 404 {
		t.Errorf("a member listing local accounts: %d", st)
	}

	// Revoking carl's invitation: its link works no more.
	carl := page.Invitations[0].ID
	if st, out := h.api(rb, nil, "DELETE", "/enterprises/acme/local-invitations/"+carl, nil); st != 204 {
		t.Fatalf("revoking carl's invitation: %d %v", st, out)
	}
	if st, _ := h.api(rb, nil, "DELETE", "/enterprises/acme/local-invitations/"+carl, nil); st != 404 {
		t.Errorf("revoking it again: %d", st)
	}
	if n := h.count(`SELECT count(*) FROM local_invitations WHERE login = 'carl' AND revoked_at IS NOT NULL`); n != 1 {
		t.Errorf("carl's invitation isn't revoked")
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'localaccount.invitation.revoked' AND resource = 'local_invitation:' || $1`, carl); n != 1 {
		t.Errorf("the revocation audited %d times", n)
	}
	if p := h.page(rb); len(p.Invitations) != 0 {
		t.Errorf("open invitations after revoking: %+v", p.Invitations)
	}

	// Disabling bea ends her session and refuses her sign-in; it asks for
	// root's passkey.
	if st, out, _ := h.do(rb, "POST", "/api/ui/enterprises/acme/local-accounts/bea/disable", nil); st != 403 || out["code"] != "passkey_required" {
		t.Errorf("disabling without a passkey: %d %v", st, out)
	}
	st, out := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts/bea/disable", nil)
	if st != 200 || out["status"] != "disabled" || out["disabled_at"] == nil {
		t.Fatalf("disabling bea: %d %v", st, out)
	}
	if st, _ := h.api(bb, nil, "GET", "/user", nil); st != 401 {
		t.Errorf("bea's session once disabled: %d", st)
	}
	if st, text := h.signIn(h.browser(), "local", people["bea"], false); st != 403 {
		t.Errorf("bea signing in, disabled: %d %s", st, text)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'localaccount.disabled' AND actor_login = 'root'
		AND detail->>'login' = 'bea' AND detail->>'changed' = 'true'`); n != 1 {
		t.Errorf("disabling audited %d times", n)
	}
	// It isn't a deactivation: nothing is purged, and the seat stays.
	if n := h.count(`SELECT count(*) FROM principals WHERE login = 'bea' AND deleted_at IS NULL AND disabled_at IS NOT NULL`); n != 1 {
		t.Errorf("bea, disabled, isn't kept")
	}
	if st, out := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts/bea/disable", nil); st != 200 || out["status"] != "disabled" {
		t.Errorf("disabling again: %d %v", st, out)
	}
	// Not yourself, nor someone who isn't a local account.
	if st, out := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts/root/disable", nil); st != 409 || out["code"] != "yourself" {
		t.Errorf("disabling yourself: %d %v", st, out)
	}
	if st, out := h.api(rb, rootKey, "DELETE", "/enterprises/acme/local-accounts/root", nil); st != 409 || out["code"] != "yourself" {
		t.Errorf("deleting yourself: %d %v", st, out)
	}
	if st, _ := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts/alice/disable", nil); st != 404 {
		t.Errorf("disabling an IdP's person: %d", st)
	}

	// Enabled again, she signs in; the session disabling ended stays ended.
	if st, out := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts/bea/enable", nil); st != 200 || out["status"] != "active" || out["disabled_at"] != nil {
		t.Fatalf("enabling bea: %d %v", st, out)
	}
	if st, _ := h.api(bb, nil, "GET", "/user", nil); st != 401 {
		t.Errorf("bea's old session once enabled: %d", st)
	}
	bb = h.browser()
	if st, to := h.signIn(bb, "local", people["bea"], false); st != 303 {
		t.Fatalf("bea signing in, enabled: %d %s", st, to)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'localaccount.enabled' AND detail->>'login' = 'bea'`); n != 1 {
		t.Errorf("enabling audited %d times", n)
	}

	// A disabled person's token is refused too, even one that slipped
	// past the revocation.
	var beaID uuid.UUID
	if err := h.db.Super.QueryRow(ctx, `SELECT id FROM principals WHERE login = 'bea'`).Scan(&beaID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Super.Exec(ctx, `UPDATE principals SET disabled_at = now() WHERE id = $1`, beaID); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.api(bb, nil, "GET", "/user", nil); st != 401 {
		t.Errorf("a disabled person's live session: %d", st)
	}
	if _, err := h.db.Super.Exec(ctx, `UPDATE principals SET disabled_at = NULL WHERE id = $1`, beaID); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.api(bb, nil, "GET", "/user", nil); st != 200 {
		t.Errorf("the session once not disabled: %d", st)
	}

	// Deleting bea: she is no local account any more, and can't be reset.
	if st, out := h.api(rb, rootKey, "DELETE", "/enterprises/acme/local-accounts/bea", nil); st != 204 {
		t.Fatalf("deleting bea: %d %v", st, out)
	}
	if st, _ := h.api(bb, nil, "GET", "/user", nil); st != 401 {
		t.Errorf("bea's session once deleted: %d", st)
	}
	if st, text := h.signIn(h.browser(), "local", people["bea"], false); st != 403 {
		t.Errorf("bea signing in, deleted: %d %s", st, text)
	}
	if n := h.count(`SELECT count(*) FROM passkeys WHERE principal_id = $1`, beaID); n != 0 {
		t.Errorf("bea's passkeys once deleted: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM principals WHERE id = $1 AND deleted_at IS NOT NULL`, beaID); n != 1 {
		t.Errorf("bea isn't deactivated")
	}
	if p := h.page(rb); p.account("bea") != nil || len(p.Accounts) != 3 {
		t.Errorf("the accounts once bea is deleted: %+v", p.Accounts)
	}
	if st, _ := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts/bea/reset", nil); st != 404 {
		t.Errorf("resetting a deleted account: %d", st)
	}
	if st, _ := h.api(rb, rootKey, "DELETE", "/enterprises/acme/local-accounts/bea", nil); st != 404 {
		t.Errorf("deleting it again: %d", st)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'localaccount.deleted' AND detail->>'login' = 'bea'`); n != 1 {
		t.Errorf("deleting audited %d times", n)
	}

	// Inactivity: after 90 days unused, the owners (alice, the fixture's,
	// and root) hear of root and eve, but root not of himself, once; dan is
	// disabled, so nobody hears of him.
	if st, _ := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts/dan/disable", nil); st != 200 {
		t.Fatalf("disabling dan: %d", st)
	}
	if n, err := h.srv.LocalInactivity(ctx); err != nil || n != 0 {
		t.Errorf("notices before 90 days: %d %v", n, err)
	}
	h.clock.advance(91 * 24 * time.Hour)
	n, err := h.srv.LocalInactivity(ctx)
	if err != nil || n == 0 || n != h.count(`SELECT count(*) FROM security_notices WHERE passkey_event = 'local_inactive'`) {
		t.Errorf("notices after 91 days: %d %v", n, err)
	}
	told := func(owner, about string) int {
		t.Helper()
		return h.count(`SELECT count(*) FROM security_notices n JOIN principals p ON p.id = n.principal_id
			WHERE n.passkey_event = 'local_inactive' AND n.subject_login = $2 AND p.login = $1`, owner, about)
	}
	if told("alice", "root") != 1 || told("alice", "eve") != 1 || told("root", "eve") != 1 || told("root", "root") != 0 {
		t.Errorf("told: alice of root %d, of eve %d; root of eve %d, of himself %d",
			told("alice", "root"), told("alice", "eve"), told("root", "eve"), told("root", "root"))
	}
	if n := h.count(`SELECT count(*) FROM security_notices WHERE passkey_event = 'local_inactive' AND subject_login IN ('dan', 'bea')`); n != 0 {
		t.Errorf("owners told of dan, disabled, or bea, deleted: %d", n)
	}
	if n, err := h.srv.LocalInactivity(ctx); err != nil || n != 0 {
		t.Errorf("notices again: %d %v", n, err)
	}
	// Mailed as security notices are, linking to the People list.
	if err := h.srv.Emails(ctx); err != nil {
		t.Fatal(err)
	}
	if n := h.count(`SELECT count(*) FROM security_notices WHERE passkey_event = 'local_inactive' AND email = 'due'`); n != 0 {
		t.Errorf("notices left unsent: %d", n)
	}
	for _, m := range h.mail.Take() {
		if strings.Contains(m.Subject, "hasn't been used") && !strings.Contains(m.Text, h.base+"/enterprises/acme/settings/local-accounts") {
			t.Errorf("the notice's link: %s", m.Text)
		}
	}
	// Used again, root isn't inactive; eve is.
	rb = h.browser()
	if st, to := h.signIn(rb, "local", rootKey, false); st != 303 {
		t.Fatalf("root signing in again: %d %s", st, to)
	}
	if p := h.page(rb); p.account("root").Inactive || !p.account("eve").Inactive || p.account("dan").Inactive {
		t.Errorf("the accounts after 91 days: %+v", p.Accounts)
	}
	// Unused for 90 days more: root's owners are told again; eve, unused
	// since, isn't told of again.
	h.clock.advance(91 * 24 * time.Hour)
	if _, err := h.srv.LocalInactivity(ctx); err != nil {
		t.Fatal(err)
	}
	if told("alice", "root") != 2 || told("alice", "eve") != 1 {
		t.Errorf("told again: alice of root %d, of eve %d", told("alice", "root"), told("alice", "eve"))
	}

	// A restore replays disabling, deleting and revoking made after its cut.
	var danID, enterprise uuid.UUID
	if err := h.db.Super.QueryRow(ctx, `SELECT id, enterprise_id FROM principals WHERE login = 'dan'`).Scan(&danID, &enterprise); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Super.Exec(ctx, `UPDATE principals SET disabled_at = NULL WHERE id = $1`, danID); err != nil {
		t.Fatal(err)
	}
	replay := func(event, resource string) string {
		t.Helper()
		rec, _ := json.Marshal(map[string]any{"event": event, "resource": resource, "enterprise_id": enterprise, "seq": 7, "hash": "00"})
		var outcome string
		if err := h.db.App.QueryRow(ctx, `SELECT outcome FROM hagane_restore_replay($1, $2)`, rec, h.clock.now()).Scan(&outcome); err != nil {
			t.Fatal(err)
		}
		return outcome
	}
	if o := replay("localaccount.disabled", "principal:"+danID.String()); o != "applied" {
		t.Errorf("replaying dan's disabling: %q", o)
	}
	if o := replay("localaccount.disabled", "principal:"+danID.String()); o != "unchanged" {
		t.Errorf("replaying it again: %q", o)
	}
	if o := replay("localaccount.deleted", "principal:"+danID.String()); o != "applied" {
		t.Errorf("replaying dan's deletion: %q", o)
	}
	if n := h.count(`SELECT count(*) FROM principals WHERE id = $1 AND deleted_at IS NOT NULL AND disabled_at IS NOT NULL`, danID); n != 1 {
		t.Errorf("dan after the replays isn't disabled and deleted")
	}
	if _, err := h.db.Super.Exec(ctx, `UPDATE local_invitations SET revoked_at = NULL WHERE id = $1`, carl); err != nil {
		t.Fatal(err)
	}
	if o := replay("localaccount.invitation.revoked", "local_invitation:"+carl); o != "applied" {
		t.Errorf("replaying the revocation: %q", o)
	}
	if o := replay("localaccount.disabled", "principal:nope"); o == "applied" || o == "" {
		t.Errorf("replaying a broken record: %q", o)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'system.restore.replayed' AND detail->'replays'->>'event' LIKE 'localaccount.%'`); n != 4 {
		t.Errorf("replays audited %d times", n)
	}
}

type localAccountRow struct {
	Login        string     `json:"login"`
	Owner        bool       `json:"owner"`
	Status       string     `json:"status"`
	Passkeys     int        `json:"passkeys"`
	Credentials  []string   `json:"credentials"`
	LastSignInAt *time.Time `json:"last_sign_in_at"`
	Inactive     bool       `json:"inactive"`
}

type localPage struct {
	Accounts    []localAccountRow `json:"accounts"`
	Invitations []struct {
		ID        string `json:"id"`
		Login     string `json:"login"`
		Email     string `json:"email"`
		CreatedBy string `json:"created_by"`
		Expired   bool   `json:"expired"`
	} `json:"invitations"`
	InactiveDays int `json:"inactive_days"`
}

func (p localPage) account(login string) *localAccountRow {
	for i := range p.Accounts {
		if p.Accounts[i].Login == login {
			return &p.Accounts[i]
		}
	}
	return nil
}

// page is the People list of acme's local accounts, as b sees it.
func (h *localHarness) page(b *http.Client) localPage {
	h.t.Helper()
	st, _, text := h.do(b, "GET", "/api/ui/enterprises/acme/local-accounts", nil)
	if st != 200 {
		h.t.Fatalf("the People list: %d %s", st, text)
	}
	var p localPage
	if err := json.Unmarshal([]byte(text), &p); err != nil {
		h.t.Fatal(err)
	}
	return p
}

// TestLocalAccountsForOperator is what forge-operator does with an
// enterprise owner's bot token: invite, follow where a person stands,
// withdraw an invitation and disable an account (passkey policy off, so a
// token passes the passkey gate).
func TestLocalAccountsForOperator(t *testing.T) {
	t.Parallel()
	h := newLocalHarness(t, nil)
	if _, err := h.db.Super.Exec(ctx, `WITH b AS (
		INSERT INTO principals (id, enterprise_id, login, kind) VALUES (gen_random_uuid(), $1, 'operator-bot', 'bot') RETURNING id),
		m AS (INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
		  SELECT $1, b.id, r.id FROM b, roles r WHERE r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner')
		INSERT INTO credentials (principal_id, kind, secret_hash) SELECT b.id, 'token', $2 FROM b`,
		fixture.EnterpriseAcme, fixture.Hash("tok-operator")); err != nil {
		t.Fatal(err)
	}
	bot := h.browser()
	call := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		st, out, _ := h.do(bot, method, "/api/v1/enterprises/acme"+path, body, "Authorization", "Bearer tok-operator")
		return st, out
	}

	// Invited: the state, and when the invitation expires.
	st, out := call("POST", "/local-accounts", map[string]any{"login": "fay"})
	if st != 201 {
		t.Fatalf("inviting fay: %d %v", st, out)
	}
	link := out["url"].(string)
	st, out = call("GET", "/local-accounts/fay", nil)
	inv, _ := out["invitation"].(map[string]any)
	if st != 200 || out["state"] != "invited" || inv == nil || inv["expires_at"] == nil || out["account"] != nil {
		t.Fatalf("fay, invited: %d %v", st, out)
	}
	// Withdrawn: gone, and the link works no more.
	if st, out := call("DELETE", "/local-invitations/"+inv["id"].(string), nil); st != 204 {
		t.Fatalf("withdrawing fay's invitation: %d %v", st, out)
	}
	if st, _ := call("GET", "/local-accounts/fay", nil); st != 404 {
		t.Errorf("fay, withdrawn: %d", st)
	}
	if st, _ := h.enrol(h.browser(), link, newPasskey(t, h.base)); st == 303 {
		t.Errorf("enrolling with a withdrawn invitation")
	}

	// Enrolled, then disabled.
	if st, out = call("POST", "/local-accounts", map[string]any{"login": "gus"}); st != 201 {
		t.Fatalf("inviting gus: %d %v", st, out)
	}
	if st, to := h.enrol(h.browser(), out["url"].(string), newPasskey(t, h.base)); st != 303 {
		t.Fatalf("gus enrolling: %d %s", st, to)
	}
	st, out = call("GET", "/local-accounts/GUS", nil)
	acct, _ := out["account"].(map[string]any)
	if st != 200 || out["state"] != "enrolled" || out["login"] != "gus" || acct == nil || acct["status"] != "active" || out["invitation"] != nil {
		t.Fatalf("gus, enrolled: %d %v", st, out)
	}
	if st, out := call("POST", "/local-accounts/gus/disable", nil); st != 200 || out["status"] != "disabled" {
		t.Fatalf("disabling gus: %d %v", st, out)
	}
	if st, out := call("GET", "/local-accounts/gus", nil); st != 200 || out["state"] != "disabled" {
		t.Errorf("gus, disabled: %d %v", st, out)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'localaccount.disabled' AND actor_login = 'operator-bot'`); n != 1 {
		t.Errorf("the bot's disabling audited %d times", n)
	}
	if st, _ := call("GET", "/local-accounts/nobody", nil); st != 404 {
		t.Errorf("nobody: %d", st)
	}
}
