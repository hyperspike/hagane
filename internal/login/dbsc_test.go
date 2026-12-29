package login_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/hyperspike/hagane/internal/dbsc"
)

// device is a browser with DBSC: its key stands in for the TPM's.
type device struct {
	key *ecdsa.PrivateKey
	b   *http.Client
}

func newDevice(t *testing.T, b *http.Client) *device {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &device{key: k, b: b}
}

// proof is a dbsc+jwt over jti, carrying the public key when register.
func (d *device) proof(t *testing.T, jti string, register bool) string {
	t.Helper()
	o := (&jose.SignerOptions{}).WithType("dbsc+jwt")
	if register {
		o.EmbedJWK = true
	}
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: d.key}, o)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := jwt.Signed(s).Claims(map[string]any{"jti": jti}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

var challengeRe = regexp.MustCompile(`challenge="([^"]+)"`)

func (h *harness) post(b *http.Client, path string, hdr map[string]string) *http.Response {
	h.t.Helper()
	req, _ := http.NewRequest("POST", h.ts.URL+path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := b.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

// only is a browser that has just b's cookie named name: one copied off
// the device.
func (h *harness) only(b *http.Client, name string) *http.Client {
	h.t.Helper()
	c := h.browser()
	u := mustURL(h.ts.URL)
	for _, ck := range b.Jar.Cookies(u) {
		if ck.Name == name {
			c.Jar.SetCookies(u, []*http.Cookie{{Name: ck.Name, Value: ck.Value, Path: "/", Secure: true}})
		}
	}
	return c
}

func TestDeviceBoundSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	b := h.browser()
	h.signIn(b, alice, "/")
	// Off: nothing offered.
	if _, _, hdr := h.send(b, "GET", "/api/ui/user", ""); hdr.Get("Secure-Session-Registration") != "" {
		t.Fatal("offered with DBSC off")
	}
	if _, err := h.db.Super.Exec(ctx, `UPDATE enterprises SET device_bound_sessions = true WHERE slug = 'acme'`); err != nil {
		t.Fatal(err)
	}
	got, _, hdr := h.send(b, "GET", "/api/ui/user", "")
	reg := hdr.Get("Secure-Session-Registration")
	m := challengeRe.FindStringSubmatch(reg)
	if got != 200 || m == nil || !strings.Contains(reg, `path="/login/dbsc/start"`) || !strings.HasPrefix(reg, "(ES256") {
		t.Fatalf("offer: %d %q", got, reg)
	}
	d := newDevice(t, b)
	// A browser without DBSC goes on as before: the session isn't bound
	// until a registration.
	if got := h.get(h.only(b, "__Host-session"), widgets); got != 200 {
		t.Fatalf("unbound session elsewhere: %d", got)
	}
	// A registration with the wrong challenge, or unsigned by its key, binds nothing.
	if r := h.post(b, dbsc.StartPath, map[string]string{"Secure-Session-Response": d.proof(t, "nope", true)}); r.StatusCode != 400 {
		t.Fatalf("wrong challenge: %d", r.StatusCode)
	}
	if r := h.post(b, dbsc.StartPath, map[string]string{"Secure-Session-Response": d.proof(t, m[1], false)}); r.StatusCode != 400 {
		t.Fatalf("no key: %d", r.StatusCode)
	}
	r := h.post(b, dbsc.StartPath, map[string]string{"Secure-Session-Response": d.proof(t, m[1], true)})
	if r.StatusCode != 200 {
		t.Fatalf("register: %d", r.StatusCode)
	}
	var sid string
	if err := h.db.Super.QueryRow(ctx, `SELECT dbsc_session_id FROM credentials WHERE dbsc_key IS NOT NULL`).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	if ev, _, _ := h.lastAuth(); ev != "auth.session.bound" {
		t.Errorf("audit %s", ev)
	}
	// Bound: the device goes on; the session cookie alone, copied off it, doesn't.
	if got := h.get(b, widgets); got != 200 {
		t.Fatalf("bound device: %d", got)
	}
	stolen := h.only(b, "__Host-session")
	if got := h.get(stolen, widgets); got != 401 {
		t.Fatalf("stolen session cookie: %d", got)
	}
	// Once twice registered, no more.
	if r := h.post(b, dbsc.StartPath, map[string]string{"Secure-Session-Response": d.proof(t, m[1], true)}); r.StatusCode != 400 {
		t.Errorf("second registration: %d", r.StatusCode)
	}
	// The bound cookie expires; the browser refreshes with the key.
	h.clock.advance(dbsc.CookieTTL + time.Minute)
	if got := h.get(b, widgets); got != 401 {
		t.Fatalf("expired bound cookie: %d", got)
	}
	id := map[string]string{"Sec-Secure-Session-Id": `"` + sid + `"`}
	r = h.post(b, dbsc.RefreshPath, id)
	ch := r.Header.Get("Secure-Session-Challenge")
	cm := regexp.MustCompile(`^"([^"]+)";id="` + regexp.QuoteMeta(sid) + `"$`).FindStringSubmatch(ch)
	if r.StatusCode != 403 || cm == nil {
		t.Fatalf("refresh without a proof: %d %q", r.StatusCode, ch)
	}
	// Another key's signature is no proof; nor is the stolen cookie's browser.
	other := newDevice(t, b)
	if r := h.post(b, dbsc.RefreshPath, map[string]string{"Sec-Secure-Session-Id": id["Sec-Secure-Session-Id"],
		"Secure-Session-Response": other.proof(t, cm[1], false)}); r.StatusCode != 403 {
		t.Fatalf("another key: %d", r.StatusCode)
	}
	if r := h.post(b, dbsc.RefreshPath, map[string]string{"Sec-Secure-Session-Id": `"someone-else"`,
		"Secure-Session-Response": d.proof(t, cm[1], false)}); r.StatusCode != 401 {
		t.Fatalf("another session id: %d", r.StatusCode)
	}
	if r := h.post(b, dbsc.RefreshPath, map[string]string{"Sec-Secure-Session-Id": id["Sec-Secure-Session-Id"],
		"Secure-Session-Response": d.proof(t, cm[1], false)}); r.StatusCode != 200 {
		t.Fatalf("refresh: %d", r.StatusCode)
	}
	if got := h.get(b, widgets); got != 200 {
		t.Fatalf("after refresh: %d", got)
	}
	if got := h.get(stolen, widgets); got != 401 {
		t.Fatalf("stolen session cookie after refresh: %d", got)
	}
	// Chromium sends the session identifier bare, not as a structured
	// string (trial of 2026-12-29, Chrome 159).
	bare := map[string]string{"Sec-Secure-Session-Id": sid}
	if r := h.post(b, dbsc.RefreshPath, bare); r.StatusCode != 403 || r.Header.Get("Secure-Session-Challenge") != ch {
		t.Fatalf("bare id, no proof: %d %q", r.StatusCode, r.Header.Get("Secure-Session-Challenge"))
	}
	bare["Secure-Session-Response"] = d.proof(t, cm[1], false)
	if r := h.post(b, dbsc.RefreshPath, bare); r.StatusCode != 200 {
		t.Fatalf("refresh with a bare id: %d", r.StatusCode)
	}
	if got := h.get(b, widgets); got != 200 {
		t.Fatalf("after the bare refresh: %d", got)
	}
	// Turned off: the bound cookie isn't asked for.
	if _, err := h.db.Super.Exec(ctx, `UPDATE enterprises SET device_bound_sessions = false WHERE slug = 'acme'`); err != nil {
		t.Fatal(err)
	}
	if got := h.get(stolen, widgets); got != 200 {
		t.Errorf("DBSC off: %d", got)
	}
}
