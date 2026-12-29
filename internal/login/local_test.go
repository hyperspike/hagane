package login_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/localaccount"
	"github.com/hyperspike/hagane/internal/login"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/scim"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/pgtest"
	"github.com/hyperspike/hagane/internal/window"
	"github.com/hyperspike/hagane/internal/window/windowtest"
)

// --- a software authenticator, with discoverable credentials ---

// passkey is one ES256 credential, answering navigator.credentials.create
// and get as a browser's authenticator would (attestation none), with its
// user handle, as a discoverable credential's assertion carries.
type passkey struct {
	t      *testing.T
	id     []byte
	key    *ecdsa.PrivateKey
	count  uint32
	origin string
	user   []byte // the user handle create was given
}

func newPasskey(t *testing.T, origin string) *passkey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 32)
	_, _ = rand.Read(id)
	return &passkey{t: t, id: id, key: k, origin: origin}
}

var b64 = base64.RawURLEncoding

func cborHead(major byte, n uint64) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n < 256:
		return []byte{major<<5 | 24, byte(n)}
	default:
		return binary.BigEndian.AppendUint16([]byte{major<<5 | 25}, uint16(n))
	}
}
func cborInt(v int) []byte {
	if v >= 0 {
		return cborHead(0, uint64(v))
	}
	return cborHead(1, uint64(-1-v))
}
func cborBytes(b []byte) []byte { return append(cborHead(2, uint64(len(b))), b...) }
func cborText(s string) []byte  { return append(cborHead(3, uint64(len(s))), s...) }
func cborMap(n int) []byte      { return cborHead(5, uint64(n)) }

func (k *passkey) authData(rpID string, attested bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	k.count++
	flags := byte(0x01 | 0x04) // user present, verified
	if attested {
		flags |= 0x40
	}
	out := append([]byte{}, h[:]...)
	out = append(out, flags)
	out = binary.BigEndian.AppendUint32(out, k.count)
	if attested {
		out = append(out, make([]byte, 16)...)
		out = binary.BigEndian.AppendUint16(out, uint16(len(k.id)))
		out = append(out, k.id...)
		x, y := k.key.X.FillBytes(make([]byte, 32)), k.key.Y.FillBytes(make([]byte, 32))
		out = append(out, cborMap(5)...)
		out = append(out, cborInt(1)...)
		out = append(out, cborInt(2)...)
		out = append(out, cborInt(3)...)
		out = append(out, cborInt(-7)...)
		out = append(out, cborInt(-1)...)
		out = append(out, cborInt(1)...)
		out = append(out, cborInt(-2)...)
		out = append(out, cborBytes(x)...)
		out = append(out, cborInt(-3)...)
		out = append(out, cborBytes(y)...)
	}
	return out
}

func (k *passkey) clientData(typ, challenge string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": k.origin, "crossOrigin": false})
	return b
}

func publicKey(t *testing.T, options any) map[string]any {
	t.Helper()
	o, _ := options.(map[string]any)
	pk, ok := o["publicKey"].(map[string]any)
	if !ok {
		t.Fatalf("options without publicKey: %v", options)
	}
	return pk
}

func (k *passkey) create(options any) map[string]any {
	k.t.Helper()
	pk := publicKey(k.t, options)
	rp, _ := pk["rp"].(map[string]any)
	rpID, _ := rp["id"].(string)
	user, _ := pk["user"].(map[string]any)
	uid, err := b64.DecodeString(user["id"].(string))
	if err != nil {
		k.t.Fatal(err)
	}
	k.user = uid
	cd := k.clientData("webauthn.create", pk["challenge"].(string))
	att := append([]byte{}, cborMap(3)...)
	att = append(att, cborText("fmt")...)
	att = append(att, cborText("none")...)
	att = append(att, cborText("attStmt")...)
	att = append(att, cborMap(0)...)
	att = append(att, cborText("authData")...)
	att = append(att, cborBytes(k.authData(rpID, true))...)
	return map[string]any{"id": b64.EncodeToString(k.id), "rawId": b64.EncodeToString(k.id), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64.EncodeToString(cd), "attestationObject": b64.EncodeToString(att),
			"transports": []string{"internal"}},
		"clientExtensionResults": map[string]any{"credProps": map[string]any{"rk": true}}}
}

func (k *passkey) get(options any) map[string]any {
	k.t.Helper()
	pk := publicKey(k.t, options)
	rpID, _ := pk["rpId"].(string)
	cd := k.clientData("webauthn.get", pk["challenge"].(string))
	ad := k.authData(rpID, false)
	h := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, ad...), h[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, k.key, digest[:])
	if err != nil {
		k.t.Fatal(err)
	}
	return map[string]any{"id": b64.EncodeToString(k.id), "rawId": b64.EncodeToString(k.id), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64.EncodeToString(cd), "authenticatorData": b64.EncodeToString(ad),
			"signature": b64.EncodeToString(sig), "userHandle": b64.EncodeToString(k.user)},
		"clientExtensionResults": map[string]any{}}
}

// --- an install without an identity provider ---

type localHarness struct {
	t     *testing.T
	base  string // the base URL Hagane names itself by, the relying party's
	db    *pgtest.DB
	ts    *httptest.Server
	clock *clock
	mail  *servertest.Mailbox
	srv   *server.Server
}

// newLocalHarness is Hagane (sign-in and /api) on the fixture, whose
// enterprises have no identity provider, named servertest.BaseURL (a
// relying party's ID can't be an address); opt changes sign-in's
// options.
func newLocalHarness(t *testing.T, opt func(*login.Options)) *localHarness {
	t.Helper()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Now()}
	mux := http.NewServeMux()
	ts := httptest.NewUnstartedServer(mux)
	ts.StartTLS()
	t.Cleanup(ts.Close)
	git := server.NewFakeGit(fixture.Now, fixture.Branches, fixture.RepoWidgets, fixture.RepoSite, fixture.RepoHandbook)
	is := issuer.New(d.App, issuer.Options{URL: "https://hagane.test"})
	if err := is.Init(ctx); err != nil {
		t.Fatal(err)
	}
	mb := &servertest.Mailbox{}
	// One secret store for both, as one process has; and passwords
	// hashed cheaply (argon2id's parameters are a test of their own).
	keys := secrets.RandomKey()
	srv := server.NewServer(&store.Store{Pool: d.App}, git, server.Options{Now: c.now, Issuer: is, BaseURL: servertest.BaseURL, Mail: mb,
		Secrets: keys, Argon2: cheapArgon2})
	mux.Handle("/api/", server.New(srv))
	o := login.Options{BaseURL: servertest.BaseURL, Now: c.now, Secrets: keys, Argon2: cheapArgon2}
	if opt != nil {
		opt(&o)
	}
	login.New(d.App, o).Register(mux)
	return &localHarness{t: t, base: servertest.BaseURL, db: d, ts: ts, clock: c, mail: mb, srv: srv}
}

// browser keeps cookies and doesn't follow redirects.
func (h *localHarness) browser() *http.Client {
	c := *h.ts.Client() // a copy: the server's client is one
	c.Jar, _ = cookiejar.New(nil)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// do sends JSON and answers the status, the body as JSON (or text) and
// the response.
func (h *localHarness) do(b *http.Client, method, path string, body any, header ...string) (int, map[string]any, string) {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		js, err := json.Marshal(body)
		if err != nil {
			h.t.Fatal(err)
		}
		rd = bytes.NewReader(js)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.ts.URL+path, rd)
	if err != nil {
		h.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := b.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	if loc := res.Header.Get("Location"); loc != "" {
		out["location"] = loc
	}
	return res.StatusCode, out, strings.TrimSpace(string(raw))
}

// invitation is a link's provider and token.
func invitation(t *testing.T, link string) (provider, token string) {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil || u.Path != "/login" || !strings.HasPrefix(u.Fragment, "invitation=") {
		t.Fatalf("an invitation link: %q", link)
	}
	return u.Query().Get("provider"), strings.TrimPrefix(u.Fragment, "invitation=")
}

// enrol uses link with key, as the enrolment page does: status, text.
func (h *localHarness) enrol(b *http.Client, link string, key *passkey) (int, string) {
	h.t.Helper()
	prov, token := invitation(h.t, link)
	st, out, text := h.do(b, "POST", "/login/"+prov+"/invitation", map[string]any{"token": token})
	if st != 200 {
		return st, text
	}
	st, out, text = h.do(b, "POST", "/login/"+prov+"/invitation/enrol", map[string]any{"token": token, "credential": key.create(out["options"]), "name": "Laptop"})
	if st == 303 {
		return st, out["location"].(string)
	}
	return st, text
}

// signIn signs b in at prov with key: the status, and where to or why not.
func (h *localHarness) signIn(b *http.Client, prov string, key *passkey, stepUp bool) (int, string) {
	h.t.Helper()
	st, out, text := h.do(b, "POST", "/login/"+prov+"/passkey/options", map[string]any{"step_up": stepUp, "return_to": "/acme"})
	if st != 200 {
		return st, text
	}
	if out["step_up"] != stepUp {
		h.t.Errorf("options' step_up %v, want %v", out["step_up"], stepUp)
	}
	st, out, text = h.do(b, "POST", "/login/"+prov+"/passkey", map[string]any{"credential": key.get(out["options"])})
	if st == 303 {
		return st, out["location"].(string)
	}
	return st, text
}

// api calls /api/ui as b's session, answering a passkey check with key
// when one is asked.
func (h *localHarness) api(b *http.Client, key *passkey, method, path string, body any) (int, map[string]any) {
	h.t.Helper()
	st, out, _ := h.do(b, method, "/api/ui"+path, body)
	if st != 403 || out["code"] != "passkey_required" || key == nil {
		return st, out
	}
	ch, _ := out["passkey"].(map[string]any)
	id, _ := ch["check_id"].(string)
	if id == "" {
		h.t.Fatalf("a passkey check without an id: %v", out)
	}
	if st, a, _ := h.do(b, "POST", "/api/ui/user/passkey-checks/"+id, map[string]any{"credential": key.get(ch["options"])}); st != 200 {
		h.t.Fatalf("answering the check: %d %v", st, a)
	}
	st, out, _ = h.do(b, method, "/api/ui"+path, body, "Passkey-Check", id)
	return st, out
}

func (h *localHarness) count(q string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.db.Super.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func (h *localHarness) invite(enterprise, login string, owner bool) localaccount.Invitation {
	h.t.Helper()
	inv, err := localaccount.Invite(ctx, h.db.Super, h.base, enterprise, login, owner, false, h.clock.now())
	if err != nil {
		h.t.Fatal(err)
	}
	return inv
}

// TestLocalAccounts is LA1 whole: the operator invites an install's first
// owner, who enrols with a passkey, signs in with it, invites someone
// else, and resets them; turning local accounts off ends it all.
func TestLocalAccounts(t *testing.T) {
	t.Parallel()
	h := newLocalHarness(t, nil)

	// The operator's invitation, for the first owner.
	first := h.invite("acme", "root", true)
	if !first.Owner || first.Reset || first.Provider != "local" || !strings.HasPrefix(first.URL, h.base+"/login?provider=local#invitation=") {
		t.Fatalf("the invitation: %+v", first)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'localaccount.invited' AND actor_kind = 'operator'`); n != 1 {
		t.Errorf("the operator's invitation audited %d times", n)
	}
	// The sign-in page offers it now.
	b0 := h.browser()
	if st, out, _ := h.do(b0, "GET", "/api/ui/identity-providers", nil); st != 200 || !strings.Contains(jsonText(out), `"local":true`) {
		t.Errorf("the sign-in page's providers: %d %v", st, out)
	}
	// GET /login/local is the sign-in page's, as its step-up is.
	if st, out, _ := h.do(b0, "GET", "/login/local?return_to=/acme", nil); st != 302 || out["location"] != "/login?provider=local&return_to=%2Facme" {
		t.Errorf("GET /login/local: %d %v", st, out["location"])
	}
	if st, out, _ := h.do(b0, "GET", "/login/local/step-up?return_to=/x", nil); st != 302 || !strings.Contains(out["location"].(string), "step_up=1") {
		t.Errorf("GET /login/local/step-up: %d %v", st, out["location"])
	}

	// Enrolling makes the account, an owner, signed in.
	rootKey := newPasskey(t, h.base)
	rb := h.browser()
	if st, to := h.enrol(rb, first.URL, rootKey); st != 303 || to != "/" {
		t.Fatalf("enrolling: %d %s", st, to)
	}
	if st, out := h.api(rb, nil, "GET", "/user", nil); st != 200 || out["login"] != "root" {
		t.Fatalf("root's session: %d %v", st, out)
	}
	var rootID uuid.UUID
	if err := h.db.Super.QueryRow(ctx, `SELECT id FROM principals WHERE login = 'root'`).Scan(&rootID); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rootKey.user, rootID[:]) {
		t.Errorf("the passkey's user handle isn't root's id")
	}
	if n := h.count(`SELECT count(*) FROM enterprise_members em JOIN roles r ON r.id = em.role_id
		WHERE em.principal_id = $1 AND r.name = 'owner' AND r.level = 'enterprise'`, rootID); n != 1 {
		t.Errorf("root isn't an owner")
	}
	if n := h.count(`SELECT count(*) FROM external_identities x JOIN identity_providers ip ON ip.id = x.provider_id
		WHERE ip.kind = 'local' AND x.subject = $1::uuid::text AND x.principal_id = $1::uuid`, rootID); n != 1 {
		t.Errorf("root isn't linked to the local provider by its id")
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event IN ('auth.local.enrolled', 'auth.login') AND actor_login = 'root'`); n != 2 {
		t.Errorf("enrolling and signing in audited %d times", n)
	}
	var acr string
	var amr []string
	if err := h.db.Super.QueryRow(ctx, `SELECT acr, amr FROM credentials WHERE principal_id = $1 AND kind = 'session'`, rootID).Scan(&acr, &amr); err != nil || acr != "phr" || len(amr) == 0 {
		t.Errorf("the session's acr %q amr %v (%v)", acr, amr, err)
	}

	// The invitation works once.
	if st, text := h.enrol(h.browser(), first.URL, newPasskey(t, h.base)); st != 403 || !strings.Contains(text, "used") {
		t.Errorf("a used invitation: %d %s", st, text)
	}

	// Signing in afresh, with the passkey alone.
	rb2 := h.browser()
	if st, to := h.signIn(rb2, "local", rootKey, false); st != 303 || to != "/acme" {
		t.Fatalf("signing in: %d %s", st, to)
	}
	if st, out := h.api(rb2, nil, "GET", "/user", nil); st != 200 || out["login"] != "root" {
		t.Fatalf("the new session: %d %v", st, out)
	}
	// Another's passkey, unknown here, signs nobody in.
	if st, text := h.signIn(h.browser(), "local", newPasskey(t, h.base), false); st != 403 {
		t.Errorf("an unknown passkey: %d %s", st, text)
	}
	// A ceremony this browser didn't begin.
	if st, _, _ := h.do(h.browser(), "POST", "/login/local/passkey", map[string]any{"credential": map[string]any{}}); st != 403 {
		t.Errorf("an assertion without a state: %d", st)
	}

	// A step-up: a fresh assertion moves the session's authenticated_at.
	h.clock.advance(time.Hour)
	if st, to := h.signIn(rb2, "local", rootKey, true); st != 303 || to != "/acme" {
		t.Fatalf("stepping up: %d %s", st, to)
	}
	var authAt time.Time
	if err := h.db.Super.QueryRow(ctx, `SELECT max(authenticated_at) FROM credentials WHERE principal_id = $1 AND kind = 'session'`, rootID).Scan(&authAt); err != nil {
		t.Fatal(err)
	}
	if want := h.clock.now().Add(-time.Minute); authAt.Before(want) {
		t.Errorf("after the step-up, authenticated_at %s, want after %s", authAt, want)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'auth.step_up' AND actor_login = 'root'`); n != 1 {
		t.Errorf("the step-up audited %d times", n)
	}

	// Root invites bea, with their passkey; she is mailed the link.
	st, out := h.api(rb2, rootKey, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "bea", "name": "Bea", "email": "bea@example.com"})
	if st != 201 || out["mailed"] != true || out["owner"] != false {
		t.Fatalf("inviting bea: %d %v", st, out)
	}
	beaLink := out["url"].(string)
	sent := h.mail.Take()
	if len(sent) != 1 || sent[0].To != "bea@example.com" || !strings.Contains(sent[0].Text, beaLink) {
		t.Errorf("the invitation's mail: %+v", sent)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'localaccount.invited' AND actor_login = 'root'`); n != 1 {
		t.Errorf("the invitation audited %d times", n)
	}
	// Taken names, and the rules.
	if st, out := h.api(rb2, rootKey, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "alice"}); st != 409 || out["code"] != "taken" {
		t.Errorf("inviting a login that's taken: %d %v", st, out)
	}
	if st, out := h.api(rb2, rootKey, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "acme"}); st != 409 || out["code"] != "taken" {
		t.Errorf("inviting an org's name: %d %v", st, out)
	}
	// Another enterprise's is no business of root's.
	if st, out := h.api(rb2, rootKey, "POST", "/enterprises/other/local-accounts", map[string]any{"login": "zed"}); st != 404 && st != 403 {
		t.Errorf("inviting in another enterprise: %d %v", st, out)
	}

	beaKey := newPasskey(t, h.base)
	bb := h.browser()
	if st, to := h.enrol(bb, beaLink, beaKey); st != 303 {
		t.Fatalf("bea enrolling: %d %s", st, to)
	}
	if st, out := h.api(bb, nil, "GET", "/user", nil); st != 200 || out["login"] != "bea" {
		t.Fatalf("bea's session: %d %v", st, out)
	}
	// Bea isn't an owner: she invites nobody, and sees no policy.
	if st, _ := h.api(bb, beaKey, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "cy"}); st != 403 && st != 404 {
		t.Errorf("a member inviting: %d", st)
	}
	if st, _ := h.api(bb, beaKey, "GET", "/enterprises/acme/local-account-policy", nil); st != 403 && st != 404 {
		t.Errorf("a member reading the policy: %d", st)
	}
	// Her last passkey is how she signs in: it stays.
	st, list := h.api(bb, nil, "GET", "/user/passkeys", nil)
	items, _ := list["items"].([]any)
	if st != 200 || len(items) != 1 {
		t.Fatalf("bea's passkeys: %d %v", st, list)
	}
	pid := items[0].(map[string]any)["id"].(string)
	if st, out := h.api(bb, beaKey, "DELETE", "/user/passkeys/"+pid, nil); st != 409 || out["code"] != "last_passkey" {
		t.Errorf("removing her last passkey: %d %v", st, out)
	}
	// Adding another asks for a discoverable one.
	if st, reg := h.api(bb, nil, "POST", "/user/passkey-registrations", map[string]any{}); st != 201 ||
		publicKey(t, reg["options"])["authenticatorSelection"].(map[string]any)["residentKey"] != "required" {
		t.Errorf("a local account's registration: %d %v", st, reg)
	}

	// Not your own.
	if st, out := h.api(rb2, rootKey, "POST", "/enterprises/acme/local-accounts/root/reset", nil); st != 409 || out["code"] != "yourself" {
		t.Errorf("resetting your own: %d %v", st, out)
	}
	if st, out := h.api(rb2, rootKey, "POST", "/enterprises/acme/local-accounts/alice/reset", nil); st != 404 {
		t.Errorf("resetting an account that isn't local: %d %v", st, out)
	}
	// Root resets bea's: nothing changes until it's used.
	st, out = h.api(rb2, rootKey, "POST", "/enterprises/acme/local-accounts/bea/reset", nil)
	if st != 201 || out["reset"] != true {
		t.Fatalf("resetting bea: %d %v", st, out)
	}
	resetLink := out["url"].(string)
	if len(h.mail.Take()) != 1 {
		t.Errorf("the reset wasn't mailed to bea")
	}
	if n := h.count(`SELECT count(*) FROM security_notices n JOIN principals p ON p.id = n.principal_id
		WHERE n.passkey_event = 'local_reset' AND p.login = 'bea' AND n.actor_login = 'root'`); n != 1 {
		t.Errorf("bea told of the reset %d times", n)
	}
	// Alice, the fixture's owner, is told; root, who did it, isn't.
	if n := h.count(`SELECT count(*) FROM security_notices n JOIN principals p ON p.id = n.principal_id
		WHERE n.passkey_event = 'local_reset_owner' AND n.subject_login = 'bea' AND p.login IN ('alice', 'root')`); n != 1 {
		t.Errorf("owners told of the reset: %d", n)
	}
	if st, _ := h.api(bb, nil, "GET", "/user", nil); st != 200 {
		t.Errorf("bea's session before the reset is used: %d", st)
	}
	newKey := newPasskey(t, h.base)
	if st, to := h.enrol(h.browser(), resetLink, newKey); st != 303 {
		t.Fatalf("enrolling with the reset: %d %s", st, to)
	}
	if st, _ := h.api(bb, nil, "GET", "/user", nil); st != 401 {
		t.Errorf("bea's old session after the reset: %d", st)
	}
	if st, text := h.signIn(h.browser(), "local", beaKey, false); st != 403 {
		t.Errorf("bea's old passkey after the reset: %d %s", st, text)
	}
	if n := h.count(`SELECT count(*) FROM passkeys k JOIN principals p ON p.id = k.principal_id WHERE p.login = 'bea'`); n != 1 {
		t.Errorf("bea's passkeys after the reset: %d", n)
	}
	beaB := h.browser()
	if st, to := h.signIn(beaB, "local", newKey, false); st != 303 {
		t.Fatalf("bea with her new passkey: %d %s", st, to)
	}

	// SCIM can't have the local provider.
	if _, err := scim.MintToken(ctx, h.db.Super, "local", "", h.clock.now()); err == nil {
		t.Errorf("a SCIM token for the local provider")
	}
	// Nor is it one of the providers owners set up.
	if st, out := h.api(rb2, nil, "GET", "/enterprises/acme/identity-providers", nil); st != 200 || strings.Contains(jsonText(out), `"local"`) {
		t.Errorf("the enterprise's identity providers: %d %v", st, out)
	}
	if st, _ := h.api(rb2, rootKey, "PATCH", "/enterprises/acme/identity-providers/local", map[string]any{"disabled": true}); st != 404 {
		t.Errorf("changing the local provider as an IdP: %d", st)
	}

	// Off: every local account is disabled, its sessions end. Alice, an
	// owner from fixture without a passkey, may do it.
	ab := h.browser()
	ab.Jar.SetCookies(mustURL(h.ts.URL), []*http.Cookie{{Name: "__Host-session", Value: fixture.SessionAlice, Path: "/", Secure: true}})
	if st, out := h.api(ab, nil, "GET", "/enterprises/acme/local-account-policy", nil); st != 200 || out["local_accounts"] != "on" || out["provider"] != "local" {
		t.Errorf("the policy: %d %v", st, out)
	}
	if st, out := h.api(ab, nil, "PATCH", "/enterprises/acme/local-account-policy", map[string]any{"local_accounts": "off"}); st != 200 || out["local_accounts"] != "off" {
		t.Fatalf("turning them off: %d %v", st, out)
	}
	if n := h.count(`SELECT count(*) FROM audit_log WHERE event = 'localaccount.policy.updated' AND actor_login = 'alice'`); n != 1 {
		t.Errorf("the policy's change audited %d times", n)
	}
	if st, _ := h.api(beaB, nil, "GET", "/user", nil); st != 401 {
		t.Errorf("bea's session with local accounts off: %d", st)
	}
	if st, _ := h.api(rb2, nil, "GET", "/user", nil); st != 401 {
		t.Errorf("root's session with local accounts off: %d", st)
	}
	if st, text := h.signIn(h.browser(), "local", newKey, false); st != 404 {
		t.Errorf("signing in with local accounts off: %d %s", st, text)
	}
	if st, out := h.api(ab, nil, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "dee"}); st != 409 || out["code"] != "local_accounts_off" {
		t.Errorf("inviting with local accounts off: %d %v", st, out)
	}
	if st, out, _ := h.do(b0, "GET", "/api/ui/identity-providers", nil); st != 200 || strings.Contains(jsonText(out), `"local":true`) {
		t.Errorf("the sign-in page with local accounts off: %d %v", st, out)
	}
	// On again: they sign in again, but their sessions stay ended.
	if st, _ := h.api(ab, nil, "PATCH", "/enterprises/acme/local-account-policy", map[string]any{"local_accounts": "on"}); st != 200 {
		t.Fatalf("turning them on")
	}
	if st, _ := h.api(beaB, nil, "GET", "/user", nil); st != 401 {
		t.Errorf("an ended session came back")
	}
	if st, to := h.signIn(h.browser(), "local", newKey, false); st != 303 {
		t.Errorf("signing in again: %d %s", st, to)
	}
	// owners: only owners' local accounts sign in, or are invited.
	if st, _ := h.api(ab, nil, "PATCH", "/enterprises/acme/local-account-policy", map[string]any{"local_accounts": "owners"}); st != 200 {
		t.Fatalf("owners only")
	}
	if st, text := h.signIn(h.browser(), "local", newKey, false); st != 403 || !strings.Contains(text, "owners") {
		t.Errorf("a member signing in with owners only: %d %s", st, text)
	}
	if st, to := h.signIn(h.browser(), "local", rootKey, false); st != 303 {
		t.Errorf("an owner signing in with owners only: %d %s", st, to)
	}
	if st, out := h.api(ab, nil, "POST", "/enterprises/acme/local-accounts", map[string]any{"login": "dee"}); st != 409 || out["code"] != "owners_only" {
		t.Errorf("inviting a member with owners only: %d %v", st, out)
	}
}

// TestLocalInvitationRefusals: an expired invitation, another
// enterprise's, a garbled one, and the operator's mistakes.
func TestLocalInvitationRefusals(t *testing.T) {
	t.Parallel()
	h := newLocalHarness(t, nil)
	h.invite("acme", "root", true)
	// Made 8 days ago: expired.
	old, err := localaccount.Invite(ctx, h.db.Super, h.base, "acme", "old", false, false, h.clock.now().Add(-8*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if st, text := h.enrol(h.browser(), old.URL, newPasskey(t, h.base)); st != 403 || !strings.Contains(text, "expired") {
		t.Errorf("an expired invitation: %d %s", st, text)
	}
	// Another enterprise's, at this one's provider.
	other := h.invite("other", "zed", true)
	if other.Provider == "local" || other.Provider == "" {
		t.Fatalf("the other enterprise's provider: %q", other.Provider)
	}
	_, token := invitation(t, other.URL)
	if st, _, text := h.do(h.browser(), "POST", "/login/local/invitation", map[string]any{"token": token}); st != 403 || !strings.Contains(text, "isn't an invitation") {
		t.Errorf("another enterprise's invitation: %d %s", st, text)
	}
	// It works where it belongs.
	if st, to := h.enrol(h.browser(), other.URL, newPasskey(t, h.base)); st != 303 {
		t.Errorf("the other enterprise's invitation at its provider: %d %s", st, to)
	}
	if st, _, _ := h.do(h.browser(), "POST", "/login/local/invitation", map[string]any{"token": "nonsense"}); st != 403 {
		t.Errorf("a made-up invitation: %d", st)
	}
	// A newer invitation for the same login replaces an older one.
	a, b := h.invite("acme", "pat", false), h.invite("acme", "pat", false)
	if st, text := h.enrol(h.browser(), a.URL, newPasskey(t, h.base)); st != 403 || !strings.Contains(text, "replaced") {
		t.Errorf("a replaced invitation: %d %s", st, text)
	}
	// An enrolment begun with one invitation doesn't finish with another.
	br := h.browser()
	prov, tb := invitation(t, b.URL)
	st, out, _ := h.do(br, "POST", "/login/"+prov+"/invitation", map[string]any{"token": tb})
	if st != 200 {
		t.Fatalf("pat's invitation: %d", st)
	}
	key := newPasskey(t, h.base)
	cred := key.create(out["options"])
	_, tr := invitation(t, h.invite("acme", "quin", false).URL)
	if st, _, text := h.do(br, "POST", "/login/"+prov+"/invitation/enrol", map[string]any{"token": tr, "credential": cred}); st != 403 {
		t.Errorf("another invitation's ceremony: %d %s", st, text)
	}
	// The operator's mistakes.
	for _, c := range []struct{ enterprise, login, want string }{
		{"acme", "alice", "taken"},
		{"acme", "-x", "can't be a login"},
		{"nope", "x", "no enterprise"},
	} {
		if _, err := localaccount.Invite(ctx, h.db.Super, h.base, c.enterprise, c.login, false, false, h.clock.now()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("invite %s/%s: %v", c.enterprise, c.login, err)
		}
	}
	if _, err := localaccount.Invite(ctx, h.db.Super, h.base, "acme", "nobody", false, true, h.clock.now()); err == nil {
		t.Errorf("resetting an account there isn't")
	}
}

// TestLocalSignInDuringMaintenance: as an IdP's, a local sign-in is kept
// during a maintenance window (the session goes to Valkey), but enrolling
// isn't; without a window both wait.
func TestLocalSignInDuringMaintenance(t *testing.T) {
	t.Parallel()
	maint := maintenance.Fixed(maintenance.State{})
	refusing := func() (string, bool) {
		st := maint.State()
		return st.Message(), st.Mode == maintenance.ReadOnly
	}
	var win *window.Window
	h := newLocalHarness(t, func(o *login.Options) {
		win, _ = windowtest.Start(t)
		o.Refusing, o.Window = refusing, win
	})
	inv := h.invite("acme", "root", true)
	key := newPasskey(t, h.base)
	if st, to := h.enrol(h.browser(), inv.URL, key); st != 303 {
		t.Fatalf("enrolling: %d %s", st, to)
	}
	pending := h.invite("acme", "pat", false)
	maint.Pin(maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromOperator, Reason: "pg upgrade"})
	sessions := h.count(`SELECT count(*) FROM credentials WHERE kind = 'session'`)
	b := h.browser()
	if st, to := h.signIn(b, "local", key, false); st != 303 {
		t.Fatalf("signing in during the window: %d %s", st, to)
	}
	if n := h.count(`SELECT count(*) FROM credentials WHERE kind = 'session'`); n != sessions {
		t.Errorf("a session written to Postgres during the window")
	}
	if st, text := h.enrol(h.browser(), pending.URL, newPasskey(t, h.base)); st != 503 {
		t.Errorf("enrolling during the window: %d %s", st, text)
	}
	if st, _, _ := h.do(b, "POST", "/login/local/passkey/options", map[string]any{"step_up": true}); st != 503 {
		t.Errorf("a step-up during the window: %d", st)
	}
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
