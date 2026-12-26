package login_test

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/crewjam/saml"
	dsig "github.com/russellhaering/goxmldsig"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/login/idptest"
)

// The rest of SAML (00178): encrypted assertions, signed requests,
// IdP-initiated sign-in and single logout.

func (h *harness) samlOption(col string, on bool) {
	h.t.Helper()
	if _, err := h.db.Super.Exec(ctx, `UPDATE identity_providers SET `+col+` = $2 WHERE id = $1`, samlPID, on); err != nil {
		h.t.Fatal(err)
	}
}

func decoded(t *testing.T, form url.Values) string {
	t.Helper()
	x, err := base64.StdEncoding.DecodeString(form.Get("SAMLResponse"))
	if err != nil {
		t.Fatal(err)
	}
	return string(x)
}

func TestSAMLEncrypted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := h.withSAML("nameid")

	// Hagane's metadata offers a certificate to sign with and encrypt to,
	// and says its requests are signed.
	resp, err := h.browser().Get(h.ts.URL + "/login/acme-saml/saml/metadata")
	if err != nil {
		t.Fatal(err)
	}
	var md saml.EntityDescriptor
	if err := xml.NewDecoder(resp.Body).Decode(&md); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	sp := md.SPSSODescriptors[0]
	uses := map[string]bool{}
	for _, k := range sp.KeyDescriptors {
		uses[k.Use] = true
	}
	if !uses["signing"] || !uses["encryption"] || sp.AuthnRequestsSigned == nil || !*sp.AuthnRequestsSigned {
		t.Fatalf("metadata keys %v, signed %v", uses, sp.AuthnRequestsSigned)
	}
	if len(sp.SingleLogoutServices) == 0 || sp.SingleLogoutServices[0].Location != h.ts.URL+"/login/acme-saml/saml/slo" {
		t.Fatalf("metadata slo %+v", sp.SingleLogoutServices)
	}

	// The AuthnRequest is signed.
	nr := h.browser()
	nr.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err = nr.Get(h.ts.URL + "/login/acme-saml")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if q := loc.Query(); q.Get("Signature") == "" || q.Get("SigAlg") != dsig.RSASHA256SignatureMethod {
		t.Fatalf("an unsigned AuthnRequest: %s", loc)
	}

	// The IdP encrypts to it, and Hagane decrypts.
	b := h.browser()
	p.signIn(persistent("alice@acme.example"))
	action, form := h.samlStart(b, widgets)
	if x := decoded(t, form); !strings.Contains(x, "EncryptedAssertion") || strings.Contains(x, "alice@acme.example") {
		t.Fatalf("not encrypted: %s", x)
	}
	if resp, body := h.samlPost(b, action, form); resp.StatusCode != 200 || resp.Request.URL.Path != widgets {
		t.Fatalf("an encrypted assertion: %d %s", resp.StatusCode, body)
	}

	// Plain assertions are taken, until the provider requires encryption.
	p.plain = true
	b = h.browser()
	action, form = h.samlStart(b, widgets)
	if !strings.Contains(decoded(t, form), "alice@acme.example") {
		t.Fatal("encrypted though plain")
	}
	if resp, body := h.samlPost(b, action, form); resp.StatusCode != 200 {
		t.Fatalf("a plain assertion: %d %s", resp.StatusCode, body)
	}
	h.samlOption("saml_require_encrypted", true)
	b = h.browser()
	action, form = h.samlStart(b, widgets)
	if resp, _ := h.samlPost(b, action, form); resp.StatusCode != 403 {
		t.Fatalf("a plain assertion, encryption required: %d", resp.StatusCode)
	}
	if ev, _, detail := h.lastAuth(); ev != "auth.login.failed" || !strings.Contains(detail, `"not_encrypted"`) {
		t.Fatalf("audit %s %s", ev, detail)
	}
	p.plain = false
	b = h.browser()
	action, form = h.samlStart(b, widgets)
	if resp, body := h.samlPost(b, action, form); resp.StatusCode != 200 {
		t.Fatalf("encrypted, encryption required: %d %s", resp.StatusCode, body)
	}

	// The key is the provider's, sealed; after a rotation the old one
	// still decrypts, so an IdP with the old certificate still works.
	var n int
	var sealed string
	if err := h.db.Super.QueryRow(ctx, `SELECT count(*), max(sealed_key) FROM saml_sp_keys WHERE provider_id = $1`, samlPID).Scan(&n, &sealed); err != nil {
		t.Fatal(err)
	}
	if n != 1 || strings.Contains(sealed, "PRIVATE") {
		t.Fatalf("%d keys, sealed %q", n, sealed[:min(len(sealed), 20)])
	}
	b = h.browser()
	action, form = h.samlStart(b, widgets) // encrypted to the current key
	if _, err := h.db.Super.Exec(ctx, `UPDATE saml_sp_keys SET retired_at = now() WHERE provider_id = $1`, samlPID); err != nil {
		t.Fatal(err)
	}
	if resp, body := h.samlPost(b, action, form); resp.StatusCode != 200 {
		t.Fatalf("encrypted to a key just retired: %d %s", resp.StatusCode, body)
	}
	if err := h.db.Super.QueryRow(ctx, `SELECT count(*) FROM saml_sp_keys WHERE provider_id = $1 AND retired_at IS NULL`, samlPID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("%d current keys after the old one retired", n)
	}
	// Past its overlap it's gone, and what was encrypted to it isn't read.
	b = h.browser()
	if _, err := h.db.Super.Exec(ctx, `DELETE FROM saml_sp_keys WHERE provider_id = $1 AND retired_at IS NULL`, samlPID); err != nil {
		t.Fatal(err)
	}
	action, form = h.samlStart(b, widgets) // a new current key, made now
	if _, err := h.db.Super.Exec(ctx, `UPDATE saml_sp_keys SET retired_at = now() - interval '8 days' WHERE provider_id = $1`, samlPID); err != nil {
		t.Fatal(err)
	}
	if resp, _ := h.samlPost(b, action, form); resp.StatusCode != 403 {
		t.Fatalf("encrypted to a key long retired: %d", resp.StatusCode)
	}
}

// idpInitiated is the IdP's unsolicited answer for Hagane, relaying relay.
func (h *harness) idpInitiated(p *samlIdP, b *http.Client, relay string) (string, url.Values) {
	h.t.Helper()
	resp, err := b.Get(p.ts.URL + "/idp-initiated?relay=" + url.QueryEscape(relay))
	if err != nil {
		h.t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	form := url.Values{}
	for _, m := range formField.FindAllSubmatch(body, -1) {
		form.Set(string(m[1]), html.UnescapeString(string(m[2])))
	}
	a := formAction.FindSubmatch(body)
	if a == nil || form.Get("SAMLResponse") == "" {
		h.t.Fatalf("no response form: %s", body)
	}
	return html.UnescapeString(string(a[1])), form
}

func TestSAMLIdPInitiated(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := h.withSAML("nameid")
	p.signIn(persistent("alice@acme.example"))

	// Off by default: an answer to no request is refused.
	b := h.browser()
	action, form := h.idpInitiated(p, b, widgets)
	if resp, _ := h.samlPost(b, action, form); resp.StatusCode != 403 {
		t.Fatalf("unsolicited, not allowed: %d", resp.StatusCode)
	}
	if ev, _, detail := h.lastAuth(); ev != "auth.login.failed" || !strings.Contains(detail, "state_mismatch") {
		t.Fatalf("audit %s %s", ev, detail)
	}

	h.samlOption("saml_allow_idp_initiated", true)
	b = h.browser()
	action, form = h.idpInitiated(p, b, widgets)
	resp, body := h.samlPost(b, action, form)
	if resp.StatusCode != 200 || resp.Request.URL.Path != widgets {
		t.Fatalf("unsolicited, allowed: %s %d %s", resp.Request.URL, resp.StatusCode, body)
	}
	if ev, login, detail := h.lastAuth(); ev != "auth.login" || login != "alice" || !strings.Contains(detail, `"idp_initiated": true`) {
		t.Fatalf("audit %s %s %s", ev, login, detail)
	}
	// Each still signs in once.
	if resp, _ := h.samlPost(h.browser(), action, form); resp.StatusCode != 403 {
		t.Fatalf("replayed: %d", resp.StatusCode)
	}
	// A RelayState that isn't a path here goes home.
	for _, relay := range []string{"https://evil.example/", "//evil.example/", "/\\evil.example"} {
		b = h.browser()
		b.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		action, form = h.idpInitiated(p, b, relay)
		resp, _ := h.samlPost(b, action, form)
		if loc := resp.Header.Get("Location"); resp.StatusCode/100 != 3 || loc != "/" {
			t.Fatalf("relay %q: %d to %q", relay, resp.StatusCode, loc)
		}
	}
	// An answer to a request still needs that request's browser.
	p.signIn(persistent("alice@acme.example"))
	action, form = h.samlStart(h.browser(), "/")
	if resp, _ := h.samlPost(h.browser(), action, form); resp.StatusCode != 403 {
		t.Fatalf("another browser's solicited answer: %d", resp.StatusCode)
	}
}

// asIdP is the test IdP as the sender of logout messages to Hagane: a
// crewjam service provider with the IdP's entity ID and key, whose peer is
// Hagane's single logout service.
func (h *harness) asIdP(p *samlIdP) *saml.ServiceProvider {
	slo := h.ts.URL + "/login/acme-saml/saml/slo"
	return &saml.ServiceProvider{EntityID: p.idp.MetadataURL.String(), Key: p.key, Certificate: p.cert,
		SignatureMethod: dsig.RSASHA256SignatureMethod,
		IDPMetadata: &saml.EntityDescriptor{EntityID: h.ts.URL + "/login/acme-saml/saml/metadata",
			IDPSSODescriptors: []saml.IDPSSODescriptor{{SSODescriptor: saml.SSODescriptor{
				SingleLogoutServices: []saml.Endpoint{{Binding: saml.HTTPRedirectBinding, Location: slo}}}}}}}
}

func inflate(t *testing.T, v string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		t.Fatal(err)
	}
	x, err := io.ReadAll(flate.NewReader(bytes.NewReader(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return string(x)
}

// samlSignedIn signs alice in by SAML in a new browser.
func (h *harness) samlSignedIn(p *samlIdP, sessionID string) *http.Client {
	h.t.Helper()
	s := persistent("alice@acme.example")
	s.ID = sessionID
	p.signIn(s)
	b := h.browser()
	action, form := h.samlStart(b, widgets)
	if resp, body := h.samlPost(b, action, form); resp.StatusCode != 200 {
		h.t.Fatalf("sign-in: %d %s", resp.StatusCode, body)
	}
	return b
}

func (h *harness) live(b *http.Client) bool {
	h.t.Helper()
	resp, err := b.Get(h.ts.URL + widgets)
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

func TestSAMLLogoutFromHagane(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := h.withSAML("nameid")
	b := h.samlSignedIn(p, "s1")
	if !h.live(b) {
		t.Fatal("not signed in")
	}

	resp, err := b.Post(h.ts.URL+"/logout", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ Redirect string }
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != 200 {
		t.Fatalf("logout: %d %v", resp.StatusCode, err)
	}
	resp.Body.Close()
	if h.live(b) {
		t.Fatal("still signed in here")
	}
	if ev, login, _ := h.lastAuth(); ev != "auth.logout" || login != "alice" {
		t.Fatalf("audit %s %s", ev, login)
	}
	u, _ := url.Parse(out.Redirect)
	q := u.Query()
	if u.Scheme+"://"+u.Host+u.Path != p.ts.URL+"/slo" || q.Get("Signature") == "" {
		t.Fatalf("redirect %s", out.Redirect)
	}
	x := inflate(t, q.Get("SAMLRequest"))
	if !strings.Contains(x, "alice@acme.example</saml:NameID>") || !strings.Contains(x, ">idx-s1</samlp:SessionIndex>") {
		t.Fatalf("LogoutRequest %s", x)
	}
	var req saml.LogoutRequest
	if err := xml.Unmarshal([]byte(x), &req); err != nil {
		t.Fatal(err)
	}

	// The IdP answers; the browser goes home.
	back, err := h.asIdP(p).MakeRedirectLogoutResponse(req.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	nr := *b
	nr.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err = nr.Get(back.String())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("logout response: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// A session OIDC signed in signs out only here.
	b = h.browser()
	h.signIn(b, idptest.User{Subject: "sub-alice", PreferredUsername: "alice"}, "/")
	resp, err = b.Post(h.ts.URL+"/logout", "", nil)
	if err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("oidc logout: %v %v", resp, err)
	}
}

func TestSAMLLogoutFromIdP(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := h.withSAML("nameid")
	one := h.samlSignedIn(p, "s1")
	two := h.samlSignedIn(p, "s2")
	idp := h.asIdP(p)
	nr := func(b *http.Client) *http.Client {
		c := *b
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return &c
	}

	// Ends the session its SessionIndex names, not the other.
	lr, err := idp.MakeLogoutRequest(h.ts.URL+"/login/acme-saml/saml/slo", "alice@acme.example", saml.WithSessionIndex("idx-s1"))
	if err != nil {
		t.Fatal(err)
	}
	u, err := idp.RedirectLogoutRequestURL(lr, "back")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := nr(one).Get(u.String())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if h.live(one) || !h.live(two) {
		t.Fatalf("after a logout of idx-s1: one %v two %v", h.live(one), h.live(two))
	}
	if ev, login, detail := h.lastAuth(); ev != "auth.logout" || login != "alice" || !strings.Contains(detail, "saml_logout") {
		t.Fatalf("audit %s %s %s", ev, login, detail)
	}
	// It answers with a signed LogoutResponse to the IdP.
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusSeeOther || loc.Path != "/slo" || loc.Query().Get("Signature") == "" || loc.Query().Get("RelayState") != "back" {
		t.Fatalf("answer %d %s", resp.StatusCode, loc)
	}
	if x := inflate(t, loc.Query().Get("SAMLResponse")); !strings.Contains(x, `InResponseTo="`+lr.ID+`"`) || !strings.Contains(x, saml.StatusSuccess) {
		t.Fatalf("LogoutResponse %s", x)
	}

	// The same request again isn't taken.
	resp, err = nr(two).Get(u.String())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 || !h.live(two) {
		t.Fatalf("replayed: %d, two %v", resp.StatusCode, h.live(two))
	}

	// One signed by someone else isn't either.
	key, cert := selfSigned(t, "impostor")
	fake := h.asIdP(p)
	fake.Key, fake.Certificate = key, cert
	lr, _ = fake.MakeLogoutRequest(h.ts.URL+"/login/acme-saml/saml/slo", "alice@acme.example")
	u, _ = fake.RedirectLogoutRequestURL(lr, "")
	if resp, err = nr(two).Get(u.String()); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 || !h.live(two) {
		t.Fatalf("an impostor's: %d, two %v", resp.StatusCode, h.live(two))
	}

	// Nor an unsigned one.
	lr, _ = idp.MakeLogoutRequest(h.ts.URL+"/login/acme-saml/saml/slo", "alice@acme.example")
	if resp, err = nr(two).Get(lr.Redirect("").String()); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 || !h.live(two) {
		t.Fatalf("unsigned: %d, two %v", resp.StatusCode, h.live(two))
	}

	// Without a SessionIndex: every session of that NameID at this provider.
	three := h.samlSignedIn(p, "s3")
	lr, _ = idp.MakeLogoutRequest(h.ts.URL+"/login/acme-saml/saml/slo", "alice@acme.example")
	u, _ = idp.RedirectLogoutRequestURL(lr, "")
	if resp, err = nr(two).Get(u.String()); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if h.live(two) || h.live(three) {
		t.Fatal("still signed in")
	}
	var left int
	if err := h.db.Super.QueryRow(ctx, `SELECT count(*) FROM credentials WHERE principal_id = $1 AND provider_id = $2
		AND revoked_at IS NULL`, fixture.Alice, samlPID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d sessions left (%v)", left, err)
	}
}
