package login_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/localpw"
)

// cheapArgon2 hashes the tests' passwords: argon2id at 64 MiB in every
// parallel test would only measure the machine.
var cheapArgon2 = localpw.Params{Memory: 1024, Time: 1, Threads: 1}

const (
	beaPassword = "correct horse battery staple"
	newPassword = "a whole other passphrase"
)

// code is secret's TOTP code now, as the harness's clock tells it.
func (h *localHarness) code(secret string) string {
	h.t.Helper()
	c, err := localpw.Code(secret, localpw.Step(h.clock.now()))
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

// nextStep moves the clock to the next TOTP step, so that a code can be
// used again.
func (h *localHarness) nextStep() { h.clock.advance(30 * time.Second) }

// totp begins an invitation's authenticator app: the status, the answer.
func (h *localHarness) totp(b *http.Client, link string) (int, map[string]any, string) {
	h.t.Helper()
	prov, token := invitation(h.t, link)
	return h.do(b, "POST", "/login/"+prov+"/invitation/totp", map[string]any{"token": token})
}

// enrolPassword sets up the app and enrols with pw and the app's code:
// the status, the answer (or why not) and the app's secret.
func (h *localHarness) enrolPassword(b *http.Client, link, pw string) (int, map[string]any, string, string) {
	h.t.Helper()
	st, out, text := h.totp(b, link)
	if st != 200 {
		return st, out, text, ""
	}
	secret := out["secret"].(string)
	prov, token := invitation(h.t, link)
	st, out, text = h.do(b, "POST", "/login/"+prov+"/invitation/enrol-password", map[string]any{"token": token, "password": pw, "code": h.code(secret)})
	return st, out, text, secret
}

// passwordSignIn signs b in at local with a password and code: the
// status, and where to or why not.
func (h *localHarness) passwordSignIn(b *http.Client, login, pw, code string, stepUp bool) (int, string) {
	h.t.Helper()
	st, out, text := h.do(b, "POST", "/login/local/password", map[string]any{"login": login, "password": pw, "code": code,
		"step_up": stepUp, "return_to": "/acme"})
	if st == 303 {
		return st, out["location"].(string)
	}
	return st, text
}

// rootAndBea is an install whose first owner, root, signs in with a
// passkey, and who invited bea: root's browser and passkey, and bea's
// invitation.
func rootAndBea(t *testing.T, h *localHarness) (*http.Client, *passkey, string) {
	t.Helper()
	first := h.invite("acme", "root", true)
	rootKey := newPasskey(t, h.base)
	rb := h.browser()
	if st, to := h.enrol(rb, first.URL, rootKey); st != 303 {
		t.Fatalf("root enrolling: %d %s", st, to)
	}
	st, out := h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "bea", "name": "Bea"})
	if st != 201 {
		t.Fatalf("inviting bea: %d %v", st, out)
	}
	return rb, rootKey, out["url"].(string)
}

// TestLocalPasswordAccount is LA2's sign-in: bea enrols with a password
// and an authenticator app instead of a passkey, gets recovery codes, and
// signs in and steps up with the password and a code; a code works once,
// a recovery code once, and a wrong answer never says what was wrong.
func TestLocalPasswordAccount(t *testing.T) {
	t.Parallel()
	h := newLocalHarness(t, nil)
	rb, rootKey, beaLink := rootAndBea(t, h)

	// The sign-in page offers the password.
	if st, out, _ := h.do(h.browser(), "GET", "/api/ui/identity-providers", nil); st != 200 || !strings.Contains(jsonText(out), `"password":true`) {
		t.Errorf("the providers: %d %v", st, out)
	}
	// The enrolment page offers bea a password.
	prov, token := invitation(t, beaLink)
	if st, out, _ := h.do(h.browser(), "POST", "/login/"+prov+"/invitation", map[string]any{"token": token}); st != 200 || out["password"] != true {
		t.Errorf("bea's invitation: %d %v", st, out)
	}

	// The app's secret, its URI and QR code.
	bb := h.browser()
	st, reg, text := h.totp(bb, beaLink)
	if st != 200 {
		t.Fatalf("beginning the app: %d %s", st, text)
	}
	secret, _ := reg["secret"].(string)
	uri, _ := reg["uri"].(string)
	qr, _ := reg["qr"].([]any)
	if len(secret) != 32 || !strings.HasPrefix(uri, "otpauth://totp/") || !strings.Contains(uri, "secret="+secret) || len(qr) < 21 {
		t.Fatalf("the app's registration: %v", reg)
	}
	enrolPw := func(pw, code string) (int, map[string]any, string) {
		return h.do(bb, "POST", "/login/"+prov+"/invitation/enrol-password", map[string]any{"token": token, "password": pw, "code": code})
	}
	// Passwords refused, each saying why, and the app waits.
	for pw, why := range map[string]string{"short": "12 to 256", "bea": "12 to 256", "q1w2e3r4t5y6": "breached", "Q1W2E3R4T5Y6": "breached"} {
		if st, _, text := enrolPw(pw, h.code(secret)); st != 400 || !strings.Contains(text, why) {
			t.Errorf("enrolling with %q: %d %s", pw, st, text)
		}
	}
	// A wrong code: the same app may try again.
	if st, _, text := enrolPw(beaPassword, "000000"); st != 403 || !strings.Contains(text, "code") {
		t.Errorf("a wrong code: %d %s", st, text)
	}
	st, out, text := enrolPw(beaPassword, h.code(secret))
	if st != 200 {
		t.Fatalf("enrolling: %d %s", st, text)
	}
	codes, _ := out["recovery_codes"].([]any)
	if len(codes) != 10 || out["location"] != "/" {
		t.Fatalf("the recovery codes: %v", out)
	}
	if st, me := h.api(bb, nil, "GET", "/user", nil); st != 200 || me["login"] != "bea" {
		t.Fatalf("bea's session: %d %v", st, me)
	}
	if n := h.count(`SELECT count(*) FROM passkeys k JOIN principals p ON p.id = k.principal_id WHERE p.login = 'bea'`); n != 0 {
		t.Errorf("bea has %d passkeys", n)
	}
	var hash string
	var sealed string
	if err := h.db.Super.QueryRow(ctx, `SELECT lp.hash, t.secret FROM local_passwords lp JOIN local_totp t USING (principal_id)
		JOIN principals p ON p.id = lp.principal_id WHERE p.login = 'bea'`).Scan(&hash, &sealed); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=1024,t=1,p=1$") || strings.Contains(sealed, secret) || !strings.HasPrefix(sealed, "hgs1:") {
		t.Errorf("what's kept: %s, %s", hash, sealed)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'auth.local.enrolled' AND actor_login = 'bea' AND detail->>'password' = 'true'`); n != 1 {
		t.Errorf("enrolling audited %d times", n)
	}

	// Signing in: the code enrolment used doesn't work again.
	b2 := h.browser()
	if st, text := h.passwordSignIn(b2, "bea", beaPassword, h.code(secret), false); st != 403 || text != "The sign-in failed. Check your login, password and code, and try again." {
		t.Errorf("enrolment's code again: %d %s", st, text)
	}
	h.nextStep()
	if st, to := h.passwordSignIn(b2, "BEA", beaPassword, h.code(secret), false); st != 303 || to != "/acme" {
		t.Fatalf("signing in: %d %s", st, to)
	}
	if st, me := h.api(b2, nil, "GET", "/user", nil); st != 200 || me["login"] != "bea" {
		t.Fatalf("the session: %d %v", st, me)
	}
	var amr []string
	if err := h.db.Super.QueryRow(ctx, `SELECT amr FROM credentials c JOIN principals p ON p.id = c.principal_id
		WHERE p.login = 'bea' AND c.kind = 'session' ORDER BY c.created_at DESC LIMIT 1`).Scan(&amr); err != nil || strings.Join(amr, " ") != "pwd otp mfa" {
		t.Errorf("the session's amr %v (%v)", amr, err)
	}
	// Each wrong answer says the same, and so does a login nobody has.
	refusals := map[string][3]string{
		"the same code again": {"bea", beaPassword, h.code(secret)},
		"a wrong password":    {"bea", "not bea's password at all", h.code(secret)},
		"nobody's login":      {"nobody", beaPassword, h.code(secret)},
		"a wrong code":        {"bea", beaPassword, "123456"},
		"an owner's login":    {"root", beaPassword, h.code(secret)},
	}
	for what, r := range refusals {
		if st, text := h.passwordSignIn(h.browser(), r[0], r[1], r[2], false); st != 403 || !strings.HasPrefix(text, "The sign-in failed.") {
			t.Errorf("%s: %d %s", what, st, text)
		}
	}

	// A recovery code in place of a code, once; the owners are told.
	h.nextStep()
	rc := strings.ToUpper(codes[0].(string))
	if st, to := h.passwordSignIn(h.browser(), "bea", beaPassword, rc, false); st != 303 {
		t.Fatalf("a recovery code: %d %s", st, to)
	}
	if st, text := h.passwordSignIn(h.browser(), "bea", beaPassword, rc, false); st != 403 {
		t.Errorf("a recovery code again: %d %s", st, text)
	}
	if n := h.count(`SELECT count(*) FROM security_notices n JOIN principals p ON p.id = n.principal_id
		WHERE n.passkey_event = 'local_recovery_used' AND p.login = 'bea'`); n != 1 {
		t.Errorf("bea told of her recovery code %d times", n)
	}
	if n := h.count(`SELECT count(*) FROM security_notices n JOIN principals p ON p.id = n.principal_id
		WHERE n.passkey_event = 'local_recovery_used_owner' AND n.subject_login = 'bea' AND p.login IN ('alice', 'root')`); n != 2 {
		t.Errorf("owners told of bea's recovery code: %d", n)
	}

	// A step-up: the password and a code again move authenticated_at.
	h.clock.advance(time.Hour)
	if st, to := h.passwordSignIn(b2, "bea", beaPassword, h.code(secret), true); st != 303 || to != "/acme" {
		t.Fatalf("stepping up: %d %s", st, to)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'auth.step_up' AND actor_login = 'bea'`); n != 1 {
		t.Errorf("the step-up audited %d times", n)
	}
	var authAt time.Time
	if err := h.db.Super.QueryRow(ctx, `SELECT max(c.authenticated_at) FROM credentials c JOIN principals p ON p.id = c.principal_id
		WHERE p.login = 'bea' AND c.kind = 'session'`).Scan(&authAt); err != nil {
		t.Fatal(err)
	}
	if authAt.Before(h.clock.now().Add(-time.Minute)) {
		t.Errorf("after the step-up, authenticated_at %s", authAt)
	}

	// A password is never an API or Git credential.
	for _, path := range []string{"/api/v1/user", "/api/ui/user"} {
		req, _ := http.NewRequestWithContext(ctx, "GET", h.ts.URL+path, nil)
		req.SetBasicAuth("bea", beaPassword)
		res, err := h.ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != 401 {
			t.Errorf("Basic auth with bea's password at %s: %d", path, res.StatusCode)
		}
	}

	// An old hash is made again with today's parameters at sign-in.
	if _, err := h.db.Super.Exec(ctx, `UPDATE local_passwords SET hash = $1 WHERE principal_id = (SELECT id FROM principals WHERE login = 'bea')`,
		localpw.Hash(beaPassword, localpw.Params{Memory: 512, Time: 2, Threads: 1})); err != nil {
		t.Fatal(err)
	}
	h.nextStep()
	if st, to := h.passwordSignIn(h.browser(), "bea", beaPassword, h.code(secret), false); st != 303 {
		t.Fatalf("signing in with an old hash: %d %s", st, to)
	}
	if err := h.db.Super.QueryRow(ctx, `SELECT hash FROM local_passwords WHERE principal_id = (SELECT id FROM principals WHERE login = 'bea')`).Scan(&hash); err != nil ||
		!strings.HasPrefix(hash, "$argon2id$v=19$m=1024,t=1,p=1$") {
		t.Errorf("the hash after signing in: %s (%v)", hash, err)
	}

	// Passkeys only: the password stops working, the page stops offering it.
	if st, out := h.api(rb, rootKey, "PATCH", "/enterprises/acme/local-account-policy", map[string]any{"local_credentials": "passkey"}); st != 200 ||
		out["local_credentials"] != "passkey" || out["local_accounts"] != "on" {
		t.Fatalf("passkeys only: %d %v", st, out)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'localaccount.policy.updated' AND detail->>'local_credentials' = 'passkey'`); n != 1 {
		t.Errorf("the policy's change audited %d times", n)
	}
	if st, out, _ := h.do(h.browser(), "GET", "/api/ui/identity-providers", nil); st != 200 || strings.Contains(jsonText(out), `"password":true`) {
		t.Errorf("the providers, passkeys only: %d %v", st, out)
	}
	h.nextStep()
	if st, text := h.passwordSignIn(h.browser(), "bea", beaPassword, h.code(secret), false); st != 403 || !strings.Contains(text, "passkey only") {
		t.Errorf("a password, passkeys only: %d %s", st, text)
	}
	// Only once the password and code were right: a wrong code, or a
	// recovery code that isn't one, says only that it failed.
	for _, c := range []string{"123456", "aaaa-bbbb-cccc"} {
		if st, text := h.passwordSignIn(h.browser(), "bea", beaPassword, c, false); st != 403 || !strings.HasPrefix(text, "The sign-in failed.") {
			t.Errorf("a wrong code %s, passkeys only: %d %s", c, st, text)
		}
	}
	if st, out := h.api(b2, nil, "POST", "/user/local-credentials/totp-registrations", nil); st != 409 || out["code"] != "passkey_only" {
		t.Errorf("an app, passkeys only: %d %v", st, out)
	}
	if st, out := h.api(rb, rootKey, "PATCH", "/enterprises/acme/local-account-policy", map[string]any{"local_credentials": "both"}); st != 400 {
		t.Errorf("a policy that isn't one: %d %v", st, out)
	}
	if st, _ := h.api(rb, rootKey, "PATCH", "/enterprises/acme/local-account-policy", map[string]any{"local_credentials": "passkey_or_password"}); st != 200 {
		t.Fatalf("passwords again: %d", st)
	}
	h.nextStep()
	if st, to := h.passwordSignIn(h.browser(), "bea", beaPassword, h.code(secret), false); st != 303 {
		t.Errorf("a password again: %d %s", st, to)
	}

	// A reset replaces the password too: with a passkey now.
	st, out = h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts/bea/reset", nil)
	if st != 201 {
		t.Fatalf("resetting bea: %d %v", st, out)
	}
	beaKey := newPasskey(t, h.base)
	if st, to := h.enrol(h.browser(), out["url"].(string), beaKey); st != 303 {
		t.Fatalf("enrolling with the reset: %d %s", st, to)
	}
	for _, table := range []string{"local_passwords", "local_totp", "local_recovery_codes"} {
		if n := h.count(`SELECT count(*) FROM ` + table + ` x JOIN principals p ON p.id = x.principal_id WHERE p.login = 'bea'`); n != 0 {
			t.Errorf("after the reset, bea has %d rows of %s", n, table)
		}
	}
	h.nextStep()
	if st, _ := h.passwordSignIn(h.browser(), "bea", beaPassword, h.code(secret), false); st != 403 {
		t.Errorf("the old password after the reset: %d", st)
	}
}

// TestLocalPasswordGuessing: after 5 failures in a row an account's next
// password sign-in waits, 1 minute doubling to 1 hour, and never for
// good; the tenth tells the person; one that works forgets them.
func TestLocalPasswordGuessing(t *testing.T) {
	t.Parallel()
	h := newLocalHarness(t, nil)
	_, _, beaLink := rootAndBea(t, h)
	st, _, text, secret := h.enrolPassword(h.browser(), beaLink, beaPassword)
	if st != 200 {
		t.Fatalf("enrolling: %d %s", st, text)
	}
	wrong := func() (int, string) {
		return h.passwordSignIn(h.browser(), "bea", "a guess at bea's password", h.code(secret), false)
	}
	for i := range 5 {
		if st, text := wrong(); st != 403 {
			t.Fatalf("failure %d: %d %s", i+1, st, text)
		}
	}
	// The sixth waits a minute, even with the right password.
	h.nextStep()
	st, out, text := h.do(h.browser(), "POST", "/login/local/password", map[string]any{"login": "bea", "password": beaPassword, "code": h.code(secret)})
	if st != 429 || !strings.Contains(text, "Wait 1 minute") {
		t.Fatalf("the sixth: %d %s %v", st, text, out)
	}
	// Then it may try again; failing doubles the wait.
	h.clock.advance(time.Minute)
	if st, _ := wrong(); st != 403 {
		t.Fatalf("after the wait: %d", st)
	}
	if st, text := wrong(); st != 429 || !strings.Contains(text, "Wait 2 minutes") {
		t.Errorf("after the sixth failure: %d %s", st, text)
	}
	for i := 7; i <= 11; i++ {
		h.clock.advance(time.Hour)
		if st, _ := wrong(); st != 403 {
			t.Fatalf("failure %d: %d", i, st)
		}
	}
	if n := h.count(`SELECT count(*) FROM security_notices n JOIN principals p ON p.id = n.principal_id
		WHERE n.passkey_event = 'local_failures' AND p.login = 'bea'`); n != 1 {
		t.Errorf("bea told of the failures %d times", n)
	}
	// Never more than an hour: the eleventh's would be 64 minutes.
	var wait time.Duration
	if err := h.db.Super.QueryRow(ctx, `SELECT until - last_at FROM local_sign_in_failures f JOIN principals p ON p.id = f.principal_id
		WHERE p.login = 'bea'`).Scan(&wait); err != nil || wait != time.Hour {
		t.Errorf("the wait after 11 failures: %s (%v)", wait, err)
	}
	h.clock.advance(time.Hour)
	if st, to := h.passwordSignIn(h.browser(), "bea", beaPassword, h.code(secret), false); st != 303 {
		t.Fatalf("the right password after the wait: %d %s", st, to)
	}
	if n := h.count(`SELECT count(*) FROM local_sign_in_failures`); n != 0 {
		t.Errorf("failures kept after a sign-in that worked: %d", n)
	}
}

// TestLocalPasswordOwners: owners sign in with passkeys only. An owner's
// invitation offers no password, an owner can't add one, and an account
// with a password is made an owner only once it has a passkey, losing
// the password.
func TestLocalPasswordOwners(t *testing.T) {
	t.Parallel()
	h := newLocalHarness(t, nil)
	rb, _, beaLink := rootAndBea(t, h)

	owner := h.invite("acme", "ann-local", true)
	prov, token := invitation(t, owner.URL)
	if st, out, _ := h.do(h.browser(), "POST", "/login/"+prov+"/invitation", map[string]any{"token": token}); st != 200 || out["password"] != false {
		t.Errorf("an owner's invitation: %d %v", st, out)
	}
	if st, _, text := h.totp(h.browser(), owner.URL); st != 403 || !strings.Contains(text, "passkey only") {
		t.Errorf("an owner's app: %d %s", st, text)
	}
	if st, out := h.api(rb, nil, "POST", "/user/local-credentials/totp-registrations", nil); st != 409 || out["code"] != "passkey_only" {
		t.Errorf("root adding an app: %d %v", st, out)
	}
	if st, out := h.api(rb, nil, "GET", "/user/local-credentials", nil); st != 200 || out["local"] != true || out["owner"] != true || out["password"] != false {
		t.Errorf("root's credentials: %d %v", st, out)
	}

	bb := h.browser()
	if st, _, text, _ := h.enrolPassword(bb, beaLink, beaPassword); st != 200 {
		t.Fatalf("bea enrolling: %d %s", st, text)
	}
	makeOwner := `INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
		SELECT p.enterprise_id, p.id, r.id FROM principals p, roles r
		WHERE p.login = 'bea' AND r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner'
		ON CONFLICT (enterprise_id, principal_id) DO UPDATE SET role_id = EXCLUDED.role_id`
	if _, err := h.db.Super.Exec(ctx, makeOwner); err == nil || !strings.Contains(err.Error(), "passkey") {
		t.Errorf("making an owner of a password-only account: %v", err)
	}
	// With a passkey (her first needs only her fresh session), she may be
	// one, and loses her password.
	beaKey := newPasskey(t, h.base)
	st, reg := h.api(bb, nil, "POST", "/user/passkey-registrations", map[string]any{})
	if st != 201 {
		t.Fatalf("bea's passkey registration: %d %v", st, reg)
	}
	cred := beaKey.create(reg["options"])
	cred["clientExtensionResults"] = map[string]any{} // Settings asks for no credProps
	if st, out := h.api(bb, nil, "POST", "/user/passkeys", map[string]any{"registration_id": reg["id"], "credential": cred}); st != 201 {
		t.Fatalf("bea adding a passkey: %d %v", st, out)
	}
	if _, err := h.db.Super.Exec(ctx, makeOwner); err != nil {
		t.Fatalf("making an owner of bea with a passkey: %v", err)
	}
	if n := h.count(`SELECT count(*) FROM local_passwords x JOIN principals p ON p.id = x.principal_id WHERE p.login = 'bea'`); n != 0 {
		t.Errorf("an owner kept her password")
	}
}

// TestLocalCredentialsSettings: a local account's own Settings. Bea, who
// signs in with a password, replaces her app, changes her password, makes
// new recovery codes, and can't remove her password without a passkey;
// carl, who signs in with a passkey, adds a password, and may then remove
// his last passkey.
func TestLocalCredentialsSettings(t *testing.T) {
	t.Parallel()
	h := newLocalHarness(t, nil)
	rb, rootKey, beaLink := rootAndBea(t, h)
	bb := h.browser()
	st, _, text, secret := h.enrolPassword(bb, beaLink, beaPassword)
	if st != 200 {
		t.Fatalf("enrolling: %d %s", st, text)
	}
	if st, out := h.api(bb, nil, "GET", "/user/local-credentials", nil); st != 200 || out["password"] != true || out["totp"] != true ||
		out["recovery_codes"] != float64(10) || out["passkeys"] != float64(0) || out["local_credentials"] != "passkey_or_password" {
		t.Errorf("bea's credentials: %d %v", st, out)
	}

	// A new app: nothing changes until its code confirms it.
	st, reg := h.api(bb, nil, "POST", "/user/local-credentials/totp-registrations", nil)
	if st != 201 {
		t.Fatalf("a new app: %d %v", st, reg)
	}
	secret2 := reg["secret"].(string)
	if st, out := h.api(bb, nil, "PUT", "/user/local-credentials/totp", map[string]any{"totp_code": "000000"}); st != 400 {
		t.Errorf("a wrong code for the new app: %d %v", st, out)
	}
	h.nextStep()
	if st, to := h.passwordSignIn(h.browser(), "bea", beaPassword, h.code(secret), false); st != 303 {
		t.Errorf("the old app before the new one's confirmed: %d %s", st, to)
	}
	if st, out := h.api(bb, nil, "PUT", "/user/local-credentials/totp", map[string]any{"totp_code": h.code(secret2)}); st != 200 || out["totp_pending"] != false {
		t.Fatalf("confirming the new app: %d %v", st, out)
	}
	h.nextStep()
	if st, _ := h.passwordSignIn(h.browser(), "bea", beaPassword, h.code(secret), false); st != 403 {
		t.Errorf("the old app after: %d", st)
	}
	if st, to := h.passwordSignIn(h.browser(), "bea", beaPassword, h.code(secret2), false); st != 303 {
		t.Errorf("the new app: %d %s", st, to)
	}

	// Changing the password needs the current one, and not a recent one.
	if st, out := h.api(bb, nil, "PUT", "/user/local-credentials/password", map[string]any{"password": newPassword}); st != 400 {
		t.Errorf("without the current password: %d %v", st, out)
	}
	if st, out := h.api(bb, nil, "PUT", "/user/local-credentials/password", map[string]any{"password": beaPassword, "current_password": beaPassword}); st != 400 ||
		!strings.Contains(jsonText(out), "last 5") {
		t.Errorf("the same password: %d %v", st, out)
	}
	if st, out := h.api(bb, nil, "PUT", "/user/local-credentials/password", map[string]any{"password": newPassword, "current_password": beaPassword}); st != 200 ||
		out["new_recovery_codes"] != nil {
		t.Fatalf("changing the password: %d %v", st, out)
	}
	if st, out := h.api(bb, nil, "PUT", "/user/local-credentials/password", map[string]any{"password": beaPassword, "current_password": newPassword}); st != 400 {
		t.Errorf("back to the last password: %d %v", st, out)
	}
	h.nextStep()
	if st, _ := h.passwordSignIn(h.browser(), "bea", beaPassword, h.code(secret2), false); st != 403 {
		t.Errorf("the old password: %d", st)
	}
	if st, to := h.passwordSignIn(h.browser(), "bea", newPassword, h.code(secret2), false); st != 303 {
		t.Errorf("the new password: %d %s", st, to)
	}

	// New recovery codes replace the old.
	st, out := h.api(bb, nil, "POST", "/user/local-credentials/recovery-codes", nil)
	codes, _ := out["new_recovery_codes"].([]any)
	if st != 201 || len(codes) != 10 || out["recovery_codes"] != float64(10) {
		t.Fatalf("new recovery codes: %d %v", st, out)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'localaccount.recovery.replaced' AND actor_login = 'bea'`); n != 1 {
		t.Errorf("new codes audited %d times", n)
	}
	// Her password is how she signs in.
	if st, out := h.api(bb, nil, "DELETE", "/user/local-credentials/password", nil); st != 409 || out["code"] != "last_credential" {
		t.Errorf("removing her only way in: %d %v", st, out)
	}

	// Carl signs in with a passkey, and adds a password and an app.
	st, out = h.api(rb, rootKey, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "carl"})
	if st != 201 {
		t.Fatalf("inviting carl: %d %v", st, out)
	}
	carlKey := newPasskey(t, h.base)
	cb := h.browser()
	if st, to := h.enrol(cb, out["url"].(string), carlKey); st != 303 {
		t.Fatalf("carl enrolling: %d %s", st, to)
	}
	st, list := h.api(cb, nil, "GET", "/user/passkeys", nil)
	items, _ := list["items"].([]any)
	if st != 200 || len(items) != 1 {
		t.Fatalf("carl's passkeys: %d %v", st, list)
	}
	carlPasskey := items[0].(map[string]any)["id"].(string)
	if st, out := h.api(cb, carlKey, "DELETE", "/user/passkeys/"+carlPasskey, nil); st != 409 || out["code"] != "last_passkey" {
		t.Errorf("carl removing his last passkey: %d %v", st, out)
	}
	if st, out := h.api(cb, carlKey, "PUT", "/user/local-credentials/password", map[string]any{"password": "carl's own passphrase"}); st != 409 || out["code"] != "no_totp" {
		t.Errorf("a password before an app: %d %v", st, out)
	}
	st, reg = h.api(cb, nil, "POST", "/user/local-credentials/totp-registrations", nil)
	if st != 201 {
		t.Fatalf("carl's app: %d %v", st, reg)
	}
	carlSecret := reg["secret"].(string)
	// He has a passkey, so it's asked for.
	if st, out, _ := h.do(cb, "PUT", "/api/ui/user/local-credentials/password", map[string]any{"password": "carl's own passphrase", "totp_code": h.code(carlSecret)}); st != 403 ||
		out["code"] != "passkey_required" {
		t.Errorf("carl's password without his passkey: %d %v", st, out)
	}
	st, out = h.api(cb, carlKey, "PUT", "/user/local-credentials/password", map[string]any{"password": "carl's own passphrase", "totp_code": h.code(carlSecret)})
	codes, _ = out["new_recovery_codes"].([]any)
	if st != 200 || len(codes) != 10 || out["password"] != true || out["totp"] != true {
		t.Fatalf("carl's first password: %d %v", st, out)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'localaccount.password.set' AND actor_login = 'carl' AND detail->>'first' = 'true'`); n != 1 {
		t.Errorf("carl's password audited %d times", n)
	}
	// Now his last passkey may go, and he signs in with the password.
	if st, out := h.api(cb, carlKey, "DELETE", "/user/passkeys/"+carlPasskey, nil); st != 204 {
		t.Fatalf("carl removing his last passkey: %d %v", st, out)
	}
	h.nextStep()
	if st, to := h.passwordSignIn(h.browser(), "carl", "carl's own passphrase", h.code(carlSecret), false); st != 303 {
		t.Errorf("carl with his password: %d %s", st, to)
	}

	// Somebody from an IdP has no local credentials.
	ab := h.browser()
	ab.Jar.SetCookies(mustURL(h.ts.URL), []*http.Cookie{{Name: "__Host-session", Value: fixture.SessionAlice, Path: "/", Secure: true}})
	if st, out := h.api(ab, nil, "GET", "/user/local-credentials", nil); st != 200 || out["local"] != false {
		t.Errorf("alice's local credentials: %d %v", st, out)
	}
	if st, out := h.api(ab, nil, "POST", "/user/local-credentials/totp-registrations", nil); st != 409 || out["code"] != "not_local" {
		t.Errorf("alice adding an app: %d %v", st, out)
	}
}
