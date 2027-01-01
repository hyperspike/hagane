package server_test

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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server/servertest"
	"github.com/hyperspike/hagane/internal/specmeta"
)

// softKey is a software WebAuthn authenticator: one ES256 credential for
// servertest's relying party, answering create and get as a browser's
// authenticator would, with attestation none.
type softKey struct {
	id     []byte
	key    *ecdsa.PrivateKey
	count  uint32
	origin string
	noUV   bool // answer without user verification
}

func newSoftKey(t *testing.T) *softKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 32)
	_, _ = rand.Read(id)
	return &softKey{id: id, key: k, origin: servertest.BaseURL}
}

var b64 = base64.RawURLEncoding

func (k *softKey) authData(rpID string, attested bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	flags := byte(0x01) // user present
	if !k.noUV {
		flags |= 0x04
	}
	if attested {
		flags |= 0x40
	}
	k.count++
	out := append([]byte{}, h[:]...)
	out = append(out, flags)
	out = binary.BigEndian.AppendUint32(out, k.count)
	if attested {
		out = append(out, make([]byte, 16)...) // AAGUID: none
		out = binary.BigEndian.AppendUint16(out, uint16(len(k.id)))
		out = append(out, k.id...)
		x, y := k.key.X.FillBytes(make([]byte, 32)), k.key.Y.FillBytes(make([]byte, 32))
		// COSE_Key: kty EC2, alg ES256, crv P-256, x, y.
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

func clientData(t *testing.T, typ, challenge, origin string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin, "crossOrigin": false})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func publicKeyOf(t *testing.T, options map[string]any) map[string]any {
	t.Helper()
	pk, ok := options["publicKey"].(map[string]any)
	if !ok {
		t.Fatalf("options without publicKey: %v", options)
	}
	return pk
}

// create answers navigator.credentials.create.
func (k *softKey) create(t *testing.T, options map[string]any) map[string]any {
	t.Helper()
	pk := publicKeyOf(t, options)
	rp, _ := pk["rp"].(map[string]any)
	rpID, _ := rp["id"].(string)
	cd := clientData(t, "webauthn.create", pk["challenge"].(string), k.origin)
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
		"clientExtensionResults": map[string]any{}}
}

// get answers navigator.credentials.get.
func (k *softKey) get(t *testing.T, options map[string]any) map[string]any {
	t.Helper()
	pk := publicKeyOf(t, options)
	rpID, _ := pk["rpId"].(string)
	cd := clientData(t, "webauthn.get", pk["challenge"].(string), k.origin)
	ad := k.authData(rpID, false)
	h := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, ad...), h[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, k.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"id": b64.EncodeToString(k.id), "rawId": b64.EncodeToString(k.id), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64.EncodeToString(cd), "authenticatorData": b64.EncodeToString(ad),
			"signature": b64.EncodeToString(sig)},
		"clientExtensionResults": map[string]any{}}
}

// A little CBOR, enough for an attestation object and a COSE key.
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

// pk is a raw caller of the UI mount as one session, for the passkey
// flows: the generated client hides the problem's passkey field behind
// the default response.
type pk struct {
	t       *testing.T
	h       *harness
	session string
}

func (h *harness) pk(session string) *pk { return &pk{t: h.t, h: h, session: session} }

func (c *pk) do(method, path string, body any, header ...string) (int, map[string]any) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.h.ts.URL+"/api/ui"+path, rd)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: c.session})
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	out := map[string]any{}
	b, _ := io.ReadAll(res.Body)
	if len(b) > 0 {
		_ = json.Unmarshal(b, &out)
	}
	return res.StatusCode, out
}

func (c *pk) must(what string, status int, method, path string, body any, header ...string) map[string]any {
	c.t.Helper()
	got, out := c.do(method, path, body, header...)
	if got != status {
		c.t.Fatalf("%s: status %d, want %d: %v", what, got, status, out)
	}
	return out
}

// register adds key as a passkey of the session's person; with a passkey
// already, the second needs a check, answered with check.
func (c *pk) register(key *softKey, name string, check *softKey) string {
	c.t.Helper()
	reg := c.must("start", 201, "POST", "/user/passkey-registrations", nil)
	body := map[string]any{"registration_id": reg["id"], "credential": key.create(c.t, reg["options"].(map[string]any))}
	if name != "" {
		body["name"] = name
	}
	if check == nil {
		return c.must("create", 201, "POST", "/user/passkeys", body)["id"].(string)
	}
	out := c.passkeyed("create", 201, check, "POST", "/user/passkeys", body)
	return out["id"].(string)
}

// passkeyCheckOf is a 403 passkey_required's check.
func passkeyCheckOf(t *testing.T, what string, out map[string]any) (id string, options map[string]any) {
	t.Helper()
	if out["code"] != "passkey_required" {
		t.Fatalf("%s: %v, want passkey_required", what, out)
	}
	p, _ := out["passkey"].(map[string]any)
	id, _ = p["check_id"].(string)
	options, _ = p["options"].(map[string]any)
	if id == "" || options == nil {
		t.Fatalf("%s: no check in %v", what, out)
	}
	return id, options
}

// passkeyed makes a gated request: refused with a check, answered with
// key, then repeated with it.
func (c *pk) passkeyed(what string, status int, key *softKey, method, path string, body any) map[string]any {
	c.t.Helper()
	_, out := c.do(method, path, body)
	id, opts := passkeyCheckOf(c.t, what, out)
	ans := c.must(what+": answer", 200, "POST", "/user/passkey-checks/"+id, map[string]any{"credential": key.get(c.t, opts)})
	if ans["state"] != "answered" {
		c.t.Fatalf("%s: answered %v", what, ans)
	}
	return c.must(what+": with the check", status, method, path, body, "Passkey-Check", id)
}

// session makes a browser session for who, signed in ago.
func (h *harness) session(who, secret string, ago time.Duration) {
	h.t.Helper()
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash, created_at)
		VALUES ($1, 'session', $2, $3)`, who, fixture.Hash(secret), fixture.Now.Add(-ago)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) super(sql string, args ...any) {
	h.t.Helper()
	if _, err := h.srv.DB.Super.Exec(ctx, sql, args...); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) notices(who string) []string {
	h.t.Helper()
	rows, err := h.srv.DB.Super.Query(ctx, `SELECT passkey_event || ':' || actor_login FROM security_notices
		WHERE principal_id = $1 AND reason = 'passkey' ORDER BY at, passkey_event`, who)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

var tokenPolicy = map[string]any{"max_lifetime_days": 0}

func TestPasskeyRegistration(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.session(fixture.Bob, "s-bob", 2*time.Hour)
	bob := h.pk("s-bob")

	l := bob.must("list", 200, "GET", "/user/passkeys", nil)
	if items := l["items"].([]any); len(items) != 0 || l["required"] != false || l["admin"] != false {
		t.Fatalf("list %v", l)
	}
	// Only a session; a token can't reach the UI's passkeys at all.
	if r, err := h.as(fixture.TokenBob).ListUserPasskeysWithResponse(ctx); err != nil || r.StatusCode() != 404 {
		t.Fatalf("a token lists: %v %v", r.StatusCode(), err)
	}

	// The first needs only the session.
	one := newSoftKey(t)
	id := bob.register(one, "laptop", nil)
	a := h.srv.Last(t)
	if a.Event != "passkey.registered" || a.Resource != "principal:"+fixture.Bob || a.Detail["name"] != "laptop" {
		t.Fatalf("audit %+v", a)
	}

	// The same authenticator again is excluded, and refused.
	reg := bob.must("start", 201, "POST", "/user/passkey-registrations", nil)
	ex, _ := publicKeyOf(t, reg["options"].(map[string]any))["excludeCredentials"].([]any)
	if len(ex) != 1 {
		t.Fatalf("exclude %v", ex)
	}

	// A registration is the session's, once, for 5 minutes.
	two := newSoftKey(t)
	reg = bob.must("start", 201, "POST", "/user/passkey-registrations", nil)
	cr := map[string]any{"registration_id": reg["id"], "credential": two.create(t, reg["options"].(map[string]any))}
	h.srv.Advance(6 * time.Minute)
	_, out := bob.do("POST", "/user/passkeys", cr)
	cid, opts := passkeyCheckOf(t, "a second passkey needs the first", out)
	bob.must("answer", 200, "POST", "/user/passkey-checks/"+cid, map[string]any{"credential": one.get(t, opts)})
	bob.must("expired registration", 409, "POST", "/user/passkeys", cr, "Passkey-Check", cid)

	// Unverified: refused.
	nouv := newSoftKey(t)
	nouv.noUV = true
	reg = bob.must("start", 201, "POST", "/user/passkey-registrations", nil)
	cr = map[string]any{"registration_id": reg["id"], "credential": nouv.create(t, reg["options"].(map[string]any))}
	_, out = bob.do("POST", "/user/passkeys", cr)
	cid, opts = passkeyCheckOf(t, "unverified", out)
	bob.must("answer", 200, "POST", "/user/passkey-checks/"+cid, map[string]any{"credential": one.get(t, opts)})
	bob.must("unverified", 400, "POST", "/user/passkeys", cr, "Passkey-Check", cid)

	two2 := bob.register(two, "", one)
	l = bob.must("list", 200, "GET", "/user/passkeys", nil)
	items := l["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["name"] != "laptop" || items[1].(map[string]any)["name"] != "Passkey" ||
		items[0].(map[string]any)["last_used_at"] == nil {
		t.Fatalf("list %v", l)
	}

	// Renaming needs nothing more.
	if r := bob.must("rename", 200, "PATCH", "/user/passkeys/"+two2, map[string]any{"name": "phone"}); r["name"] != "phone" {
		t.Fatalf("rename %v", r)
	}
	bob.must("rename a stranger's", 404, "PATCH", "/user/passkeys/"+uuid.NewString(), map[string]any{"name": "x"})

	// Removing needs a passkey, from a session that signed in a while ago.
	bob.passkeyed("remove", 204, two, "DELETE", "/user/passkeys/"+id, nil)
	if a := h.srv.Last(t); a.Event != "passkey.removed" || a.Detail["passkey"] == nil {
		t.Fatalf("audit %+v", a)
	}
	// A fresh sign-in may remove one without (one lost).
	h.session(fixture.Bob, "s-bob-fresh", 5*time.Minute)
	h.pk("s-bob-fresh").must("remove, freshly signed in", 204, "DELETE", "/user/passkeys/"+two2, nil)

	if got := h.notices(fixture.Bob); !slices.Equal(got, []string{"registered:", "registered:", "removed:", "removed:"}) {
		t.Fatalf("notices %v", got)
	}
}

func TestPasskeyGate(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.session(fixture.Alice, "s-alice", 2*time.Hour)
	alice := h.pk("s-alice")

	// Policy off, no passkey: no check.
	alice.must("no passkey", 200, "PUT", "/enterprises/acme/token-policy", tokenPolicy)

	key := newSoftKey(t)
	alice.register(key, "key", nil)

	// Now her gated operations ask for it, bound to the request.
	_, out := alice.do("PUT", "/enterprises/acme/token-policy", tokenPolicy)
	id, opts := passkeyCheckOf(t, "with a passkey", out)
	if p := out["passkey"].(map[string]any); p["operation"] != "setEnterpriseTokenPolicy" {
		t.Fatalf("challenge %v", p)
	}
	pkOpts := publicKeyOf(t, opts)
	if pkOpts["userVerification"] != "required" || pkOpts["rpId"] != "hagane.test" || len(pkOpts["allowCredentials"].([]any)) != 1 {
		t.Fatalf("options %v", pkOpts)
	}
	// An ungated one doesn't.
	alice.must("ungated", 200, "PUT", "/orgs/acme/email", map[string]any{"content": "link"})

	// A wrong answer is audited, and the check stays open.
	stranger := newSoftKey(t)
	stranger.id = key.id // the right id, the wrong key
	alice.must("wrong key", 400, "POST", "/user/passkey-checks/"+id, map[string]any{"credential": stranger.get(t, opts)})
	if a := h.srv.Last(t); a.Event != "passkey.check.failed" || a.Detail["operation"] != "setEnterpriseTokenPolicy" {
		t.Fatalf("audit %+v", a)
	}
	key.noUV = true
	alice.must("unverified", 400, "POST", "/user/passkey-checks/"+id, map[string]any{"credential": key.get(t, opts)})
	key.noUV = false
	// Another session can't answer it, or use it.
	h.session(fixture.Alice, "s-alice-2", 2*time.Hour)
	other := h.pk("s-alice-2")
	other.must("another session answers", 404, "POST", "/user/passkey-checks/"+id, map[string]any{"credential": key.get(t, opts)})
	alice.must("answer", 200, "POST", "/user/passkey-checks/"+id, map[string]any{"credential": key.get(t, opts)})
	alice.must("answered twice", 409, "POST", "/user/passkey-checks/"+id, map[string]any{"credential": key.get(t, opts)})
	_, out = other.do("PUT", "/enterprises/acme/token-policy", tokenPolicy, "Passkey-Check", id)
	passkeyCheckOf(t, "another session's check", out)
	// Another request can't use it.
	_, out = alice.do("PUT", "/enterprises/acme/token-policy", map[string]any{"max_lifetime_days": 366}, "Passkey-Check", id)
	passkeyCheckOf(t, "another body", out)
	alice.must("with the check", 200, "PUT", "/enterprises/acme/token-policy", tokenPolicy, "Passkey-Check", id)
	a := h.srv.Last(t)
	if pk, _ := a.Detail["passkey"].(map[string]any); a.Event != "enterprise.tokenpolicy.updated" || pk["check"] != id || a.ApprovalID != "" {
		t.Fatalf("audit %+v", a)
	}
	// Once.
	_, out = alice.do("PUT", "/enterprises/acme/token-policy", tokenPolicy, "Passkey-Check", id)
	passkeyCheckOf(t, "used", out)

	// Answered, it lasts 5 minutes.
	_, out = alice.do("PUT", "/enterprises/acme/token-policy", tokenPolicy)
	id, opts = passkeyCheckOf(t, "again", out)
	alice.must("answer", 200, "POST", "/user/passkey-checks/"+id, map[string]any{"credential": key.get(t, opts)})
	h.srv.Advance(6 * time.Minute)
	_, out = alice.do("PUT", "/enterprises/acme/token-policy", tokenPolicy, "Passkey-Check", id)
	passkeyCheckOf(t, "stale", out)
	if c := alice.must("the check", 200, "GET", "/user/passkey-checks/"+id, nil); c["state"] != "expired" {
		t.Fatalf("check %v", c)
	}

	// A handler's own check: giving the owner role.
	alice.must("make a member", 200, "PUT", "/orgs/acme/members/dave", map[string]any{"role": "member"})
	alice.passkeyed("make an owner", 200, key, "PUT", "/orgs/acme/members/dave", map[string]any{"role": "owner"})

	// With the policy off, tokens aren't asked.
	if st, out := h.token(fixture.TokenAlice, "PUT", "/enterprises/acme/token-policy", tokenPolicy); st != 200 {
		t.Fatalf("token, policy off: %d %v", st, out)
	}
	// Required: tokens are refused, without a check.
	alice.passkeyed("require", 200, key, "PATCH", "/enterprises/acme/passkey-policy", map[string]any{"mode": "required"})
	st, out := h.token(fixture.TokenAlice, "PUT", "/enterprises/acme/token-policy", tokenPolicy)
	if pk, _ := out["passkey"].(map[string]any); st != 403 || out["code"] != "passkey_required" || pk["check_id"] != nil {
		t.Fatalf("token, required: %d %v", st, out)
	}
}

func TestPasskeyPolicyGrace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.session(fixture.Alice, "s-alice", 2*time.Hour)
	alice := h.pk("s-alice")
	alice.must("two-person needs required", 400, "PATCH", "/enterprises/acme/passkey-policy", map[string]any{"two_person": true})
	p := alice.must("require", 200, "PATCH", "/enterprises/acme/passkey-policy", map[string]any{"mode": "required", "grace_days": 7})
	if p["mode"] != "required" || p["required_since"] == nil || !strings.HasPrefix(p["enrol_by"].(string), "2026-12-27") {
		t.Fatalf("policy %v", p)
	}
	if a := h.srv.Last(t); a.Event != "enterprise.passkeypolicy.updated" {
		t.Fatalf("audit %+v", a)
	}
	l := alice.must("list", 200, "GET", "/user/passkeys", nil)
	if l["required"] != true || l["admin"] != true || l["enrol_by"] == nil {
		t.Fatalf("list %v", l)
	}
	e := alice.must("enrolment", 200, "GET", "/enterprises/acme/passkey-enrolment", nil)
	if items := e["items"].([]any); len(items) != 1 || items[0].(map[string]any)["login"] != "alice" || items[0].(map[string]any)["passkeys"] != float64(0) {
		t.Fatalf("enrolment %v", e)
	}
	// A member can't see it.
	h.session(fixture.Bob, "s-bob", time.Hour)
	h.pk("s-bob").must("a member", 403, "GET", "/enterprises/acme/passkey-enrolment", nil)

	// Within the grace, her gated operations go through.
	alice.must("within the grace", 200, "PUT", "/enterprises/acme/token-policy", tokenPolicy)
	// After it, they're refused until she adds one; others aren't.
	h.srv.Advance(8 * 24 * time.Hour)
	_, out := alice.do("PUT", "/enterprises/acme/token-policy", tokenPolicy)
	if pk, _ := out["passkey"].(map[string]any); out["code"] != "passkey_required" || pk["enrol"] != "/settings/passkeys" || pk["check_id"] != nil {
		t.Fatalf("after the grace %v", out)
	}
	alice.must("ungated", 200, "PUT", "/orgs/acme/email", map[string]any{"content": "link"})
	// Adding one is never refused.
	key := newSoftKey(t)
	id := alice.register(key, "key", nil)
	alice.passkeyed("with one", 200, key, "PUT", "/enterprises/acme/token-policy", tokenPolicy)
	// Not her last one, while it's required of her.
	_, out = alice.do("DELETE", "/user/passkeys/"+id, nil)
	cid, opts := passkeyCheckOf(t, "remove", out)
	alice.must("answer", 200, "POST", "/user/passkey-checks/"+cid, map[string]any{"credential": key.get(t, opts)})
	alice.must("the last", 409, "DELETE", "/user/passkeys/"+id, nil, "Passkey-Check", cid)
}

// token calls the API mount with a bearer token.
func (h *harness) token(tok, method, path string, body any) (int, map[string]any) {
	h.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		h.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.ts.URL+"/api/v1"+path, bytes.NewReader(b))
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func TestPasskeyTwoPerson(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// Dave is an owner of the enterprise too.
	h.super(`INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
		SELECT $1, $2, id FROM roles WHERE enterprise_id IS NULL AND level = 'enterprise' AND name = 'owner'`, fixture.EnterpriseAcme, fixture.Dave)
	h.session(fixture.Alice, "s-alice", 2*time.Hour)
	h.session(fixture.Dave, "s-dave", 2*time.Hour)
	h.session(fixture.Bob, "s-bob", 2*time.Hour)
	alice, dave, bob := h.pk("s-alice"), h.pk("s-dave"), h.pk("s-bob")
	ak, dk := newSoftKey(t), newSoftKey(t)
	alice.register(ak, "alice's", nil)
	alice.passkeyed("require", 200, ak, "PATCH", "/enterprises/acme/passkey-policy", map[string]any{"mode": "required", "two_person": true})

	// A two-person operation: her check waits for another admin.
	retention := map[string]any{"deleted_retention_days": 30}
	_, out := alice.do("PUT", "/enterprises/acme/retention", retention)
	id, opts := passkeyCheckOf(t, "two-person", out)
	if out["passkey"].(map[string]any)["two_person"] != true {
		t.Fatalf("challenge %v", out)
	}
	c := alice.must("answer", 200, "POST", "/user/passkey-checks/"+id, map[string]any{"credential": ak.get(t, opts)})
	if c["state"] != "pending" || c["two_person"] != true {
		t.Fatalf("check %v", c)
	}
	_, out = alice.do("PUT", "/enterprises/acme/retention", retention, "Passkey-Check", id)
	if out["code"] != "passkey_approval_pending" {
		t.Fatalf("pending %v", out)
	}
	// Those who could do it are told; she isn't, and bob isn't.
	if got := h.notices(fixture.Dave); !slices.Equal(got, []string{"approval:alice"}) {
		t.Fatalf("dave's notices %v", got)
	}
	if got := h.notices(fixture.Bob); len(got) != 0 {
		t.Fatalf("bob's notices %v", got)
	}

	// She can't approve her own; bob can't see it.
	if l := alice.must("her list", 200, "GET", "/user/passkey-approvals", nil); len(l["items"].([]any)) != 0 {
		t.Fatalf("her list %v", l)
	}
	if l := bob.must("bob's list", 200, "GET", "/user/passkey-approvals", nil); len(l["items"].([]any)) != 0 {
		t.Fatalf("bob's list %v", l)
	}
	l := dave.must("dave's list", 200, "GET", "/user/passkey-approvals", nil)
	items := l["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["requester"] != "alice" || items[0].(map[string]any)["operation"] != "updateRetention" {
		t.Fatalf("dave's list %v", l)
	}
	// Dave has no passkey: he can't approve, grace or not.
	_, out = dave.do("POST", "/user/passkey-approvals/"+id+"/approve", map[string]any{})
	if pk, _ := out["passkey"].(map[string]any); out["code"] != "passkey_required" || pk["enrol"] == nil {
		t.Fatalf("dave without a passkey %v", out)
	}
	dave.register(dk, "dave's", nil)
	_, out = alice.do("POST", "/user/passkey-approvals/"+id+"/approve", map[string]any{})
	aid, aopts := passkeyCheckOf(t, "her own", out)
	alice.must("answer", 200, "POST", "/user/passkey-checks/"+aid, map[string]any{"credential": ak.get(t, aopts)})
	alice.must("her own", 404, "POST", "/user/passkey-approvals/"+id+"/approve", map[string]any{}, "Passkey-Check", aid)
	dave.passkeyed("approve", 204, dk, "POST", "/user/passkey-approvals/"+id+"/approve", map[string]any{})
	if a := h.srv.Last(t); a.Event != "passkey.approval.approved" || a.Detail["requester"] != "alice" {
		t.Fatalf("audit %+v", a)
	}
	if c := alice.must("the check", 200, "GET", "/user/passkey-checks/"+id, nil); c["state"] != "approved" || c["decided_by"] != "dave" {
		t.Fatalf("check %v", c)
	}
	alice.must("approved", 200, "PUT", "/enterprises/acme/retention", retention, "Passkey-Check", id)
	a := h.srv.Last(t)
	if a.Event != "retention.updated" || a.ApprovalID != id || a.ApprovedBy != "dave" {
		t.Fatalf("audit %+v", a)
	}

	// A rejected one says so.
	_, out = alice.do("PUT", "/enterprises/acme/retention", retention)
	id, opts = passkeyCheckOf(t, "again", out)
	alice.must("answer", 200, "POST", "/user/passkey-checks/"+id, map[string]any{"credential": ak.get(t, opts)})
	dave.must("reject", 204, "POST", "/user/passkey-approvals/"+id+"/reject", map[string]any{"reason": "not today"})
	_, out = alice.do("PUT", "/enterprises/acme/retention", retention, "Passkey-Check", id)
	if out["code"] != "passkey_approval_rejected" || !strings.Contains(out["detail"].(string), "not today") {
		t.Fatalf("rejected %v", out)
	}
	// One nobody decides expires in an hour.
	_, out = alice.do("PUT", "/enterprises/acme/retention", retention)
	id, opts = passkeyCheckOf(t, "again", out)
	alice.must("answer", 200, "POST", "/user/passkey-checks/"+id, map[string]any{"credential": ak.get(t, opts)})
	h.srv.Advance(61 * time.Minute)
	if l := dave.must("expired", 200, "GET", "/user/passkey-approvals", nil); len(l["items"].([]any)) != 0 {
		t.Fatalf("expired %v", l)
	}
	dave.passkeyed("approve an expired one", 404, dk, "POST", "/user/passkey-approvals/"+id+"/approve", map[string]any{})

	// A required (not two-person) operation needs no second admin.
	alice.passkeyed("required only", 200, ak, "PUT", "/enterprises/acme/token-policy", tokenPolicy)
}

func TestPasskeyReset(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.super(`INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
		SELECT $1, $2, id FROM roles WHERE enterprise_id IS NULL AND level = 'enterprise' AND name = 'owner'`, fixture.EnterpriseAcme, fixture.Dave)
	h.session(fixture.Alice, "s-alice", 2*time.Hour)
	h.session(fixture.Dave, "s-dave", 2*time.Hour)
	alice, dave := h.pk("s-alice"), h.pk("s-dave")
	ak, dk := newSoftKey(t), newSoftKey(t)
	alice.register(ak, "one", nil)
	alice.register(newSoftKey(t), "two", ak)

	l := dave.must("her passkeys", 200, "GET", "/enterprises/acme/members/alice/passkeys", nil)
	if items := l["items"].([]any); len(items) != 2 || items[0].(map[string]any)["name"] == items[1].(map[string]any)["name"] {
		t.Fatalf("list %v", l)
	}
	// Only with his own passkey.
	_, out := dave.do("DELETE", "/enterprises/acme/members/alice/passkeys", nil)
	if pk, _ := out["passkey"].(map[string]any); out["code"] != "passkey_required" || pk["enrol"] == nil {
		t.Fatalf("without a passkey %v", out)
	}
	dave.register(dk, "dave's", nil)
	r := dave.passkeyed("reset", 200, dk, "DELETE", "/enterprises/acme/members/alice/passkeys", nil)
	if r["removed"] != float64(2) {
		t.Fatalf("reset %v", r)
	}
	a := h.srv.Last(t)
	if a.Event != "passkey.reset" || a.Resource != "principal:"+fixture.Alice || a.Detail["removed"] != float64(2) {
		t.Fatalf("audit %+v", a)
	}
	if got := h.notices(fixture.Alice); !slices.Contains(got, "reset:dave") {
		t.Fatalf("notices %v", got)
	}
	if l := alice.must("hers", 200, "GET", "/user/passkeys", nil); len(l["items"].([]any)) != 0 {
		t.Fatalf("hers %v", l)
	}
	// Not himself; nobody unknown.
	dave.passkeyed("himself", 409, dk, "DELETE", "/enterprises/acme/members/dave/passkeys", nil)
	dave.passkeyed("nobody", 404, dk, "DELETE", "/enterprises/acme/members/nobody/passkeys", nil)

	// She is told by email, as security notices are.
	h.super(`INSERT INTO identity_providers (id, enterprise_id, slug, issuer, client_id) VALUES ($1, $2, 'acme', 'https://a.example', 'x')`,
		idpAcme, fixture.EnterpriseAcme)
	h.super(`INSERT INTO external_identities (provider_id, subject, principal_id, email) VALUES ($1, 'alice', $2, 'alice@example.com')`,
		idpAcme, fixture.Alice)
	if err := h.srv.Emails(ctx); err != nil {
		t.Fatal(err)
	}
	var reset bool
	for _, m := range h.srv.Mail.Take() {
		if m.To == "alice@example.com" && strings.Contains(m.Subject, "reset your passkeys") && strings.Contains(m.Text, "dave removed all") {
			reset = true
		}
	}
	if !reset {
		t.Fatal("alice wasn't mailed")
	}
}

// TestPasskeyCountsAsStepUp: a passkey check answered for the request
// stands in for the risky operation's step-up when the sign-in has aged
// past the max age meanwhile, but never for a session marked for step-up
// (docs/design/passkey-admin-approval.md §7).
func TestPasskeyCountsAsStepUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	key := newSoftKey(t)
	// Adding a first passkey is itself a risky operation: an old sign-in
	// is asked to step up, a recent one isn't.
	h.idpSession("s-old", 2*time.Hour)
	reg := h.pk("s-old").must("start", 201, "POST", "/user/passkey-registrations", nil)
	_, out := h.pk("s-old").do("POST", "/user/passkeys", map[string]any{"registration_id": reg["id"], "credential": key.create(t, reg["options"].(map[string]any))})
	if out["code"] != "step_up_required" || out["sign_in"] != "/login/acme-idp/step-up" {
		t.Fatalf("first passkey, old sign-in: %v", out)
	}
	h.idpSession("s-new", time.Minute)
	h.pk("s-new").register(key, "key", nil)

	// setEnterpriseTokenPolicy is x-step-up and x-passkey. Signed in 14
	// minutes ago (the max age is 15), it asks for the passkey; answered,
	// the sign-in then ages past the max age.
	h.idpSession("s-aging", 14*time.Minute)
	aging := h.pk("s-aging")
	_, out = aging.do("PUT", "/enterprises/acme/token-policy", tokenPolicy)
	id, opts := passkeyCheckOf(t, "within the max age", out)
	aging.must("answer", 200, "POST", "/user/passkey-checks/"+id, map[string]any{"credential": key.get(t, opts)})
	h.srv.Advance(2 * time.Minute)
	if _, out := aging.do("PUT", "/enterprises/acme/token-policy", tokenPolicy); out["code"] != "step_up_required" {
		t.Fatalf("past the max age, no check: %v", out)
	}
	if _, out := aging.do("PUT", "/enterprises/acme/token-policy", map[string]any{"max_lifetime_days": 30}, "Passkey-Check", id); out["code"] != "step_up_required" {
		t.Fatalf("past the max age, a check for another request: %v", out)
	}
	aging.must("past the max age, with the check", 200, "PUT", "/enterprises/acme/token-policy", tokenPolicy, "Passkey-Check", id)

	// A session marked for step-up isn't cleared by a passkey.
	sid := h.idpSession("s-marked", time.Minute)
	marked := h.pk("s-marked")
	_, out = marked.do("PUT", "/enterprises/acme/token-policy", tokenPolicy)
	id, opts = passkeyCheckOf(t, "before the mark", out)
	marked.must("answer", 200, "POST", "/user/passkey-checks/"+id, map[string]any{"credential": key.get(t, opts)})
	h.super(`UPDATE credentials SET step_up_after = authenticated_at + interval '1 second' WHERE id = $1`, sid)
	if _, out := marked.do("PUT", "/enterprises/acme/token-policy", tokenPolicy, "Passkey-Check", id); out["code"] != "step_up_required" {
		t.Fatalf("marked, with the check: %v", out)
	}
	if c := marked.must("the check", 200, "GET", "/user/passkey-checks/"+id, nil); c["state"] != "answered" {
		t.Fatalf("the check was taken: %v", c)
	}
}

// TestPasskeyGatedOperations is the list of x-passkey operations
// (docs/design/passkey-admin-approval.md §6): a new one is added here,
// and to the design, on purpose.
func TestPasskeyGatedOperations(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"createEnterpriseIdentityProvider": "two-person", "updateEnterpriseIdentityProvider": "two-person", "setOrgSso": "two-person",
		"updateAuditSettings": "two-person", "deleteAuditStream": "two-person", "updateRetention": "two-person",
		"releaseLegalHold": "two-person", "deleteOrganization": "two-person", "updatePasskeyPolicy": "two-person",

		"setEnterpriseIPAllowlist": "required", "setOrgIPAllowlist": "required", "setEnterpriseTokenPolicy": "required",
		"setOrgTokenPolicy": "required", "rotateEnterpriseIdpSamlKey": "required",
		"createTrustDomain": "required", "updateTrustDomain": "required", "createAgentIssuer": "required",
		"addEnterpriseSSHCertificateAuthority": "required", "createEnterpriseBotToken": "required",
		"createAuditStream": "required", "updateAuditStream": "required",
		"createSsfTransmitterReceiver": "required", "createSsfTransmitterStream": "required", "rotateSsfTransmitterReceiverToken": "required", "updateSignalSettings": "required",
		"createRole": "required", "updateRole": "required", "deleteRole": "required",
		"unfreezeEnterpriseMember": "required", "unfreezeEnterpriseMemberCredential": "required",
		"unfreezeOrgMember": "required", "unfreezeOrgMemberCredential": "required",
		"startEmergencyOverride": "required",
		"createUserPasskey":      "required", "approvePasskeyApproval": "required", "resetMemberPasskeys": "required",

		"deleteUserPasskey": "or-step-up",

		// The other ent branches' (each design's passkey section).
		"startImpersonation": "required", "blockOrgPerson": "required",
		"shredAuditSubject": "two-person", "updateAuditLake": "required", "deleteAuditLake": "required",
		"setTenantKey": "required", "rotateTenantKey": "required", "deleteTenantKey": "two-person",
		"setEnterpriseStorage": "required", "setOrgStorageQuota": "required", "deleteOrgStorageQuota": "required",

		// Local accounts (docs/design/local-accounts.md).
		"inviteLocalAccount": "two-person", "resetLocalAccount": "two-person", "updateLocalAccountPolicy": "two-person",
		"setLocalPassword": "required", "confirmLocalTotp": "required", "createLocalRecoveryCodes": "required", "deleteLocalPassword": "required",
		"disableLocalAccount": "required", "deleteLocalAccount": "required", "enableLocalAccount": "two-person",

		// OAuth apps (docs/design/tool-compat.md §5): the enterprise's sign
		// people in, trusted ones without asking them.
		"createEnterpriseOAuthApp": "required", "updateEnterpriseOAuthApp": "required", "regenerateEnterpriseOAuthAppSecret": "required",
	}
	got := map[string]string{}
	for id, op := range specmeta.Operations {
		if op.Passkey != "" {
			got[id] = op.Passkey
		}
	}
	for id, m := range want {
		if got[id] != m {
			t.Errorf("%s: x-passkey %q, want %q", id, got[id], m)
		}
	}
	for id, m := range got {
		if _, ok := want[id]; !ok {
			t.Errorf("%s: x-passkey %q, not in the list", id, m)
		}
	}
}
