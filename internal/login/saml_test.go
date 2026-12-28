package login_test

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/xml"
	"html"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewjam/saml"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/login/samlmeta"
)

// samlIdP is a SAML identity provider for tests: crewjam/saml's, signing
// with its own key, for whoever the test says is signed in.
type samlIdP struct {
	t    *testing.T
	ts   *httptest.Server
	idp  *saml.IdentityProvider
	key  *rsa.PrivateKey
	cert *x509.Certificate
	sp   string // Hagane's SP metadata URL

	mu      sync.Mutex
	session *saml.Session
	extra   []saml.Attribute
	// plain: assertions aren't encrypted, as though Hagane's metadata
	// offered no certificate for it.
	plain bool
	// slo is what came to its single logout service, each a raw query.
	slo []string
	// forced: the last AuthnRequest had ForceAuthn="true".
	forced bool
}

func selfSigned(t *testing.T, cn string) (*rsa.PrivateKey, *x509.Certificate) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return key, cert
}

func startSAMLIdP(t *testing.T) *samlIdP {
	t.Helper()
	p := &samlIdP{t: t}
	p.key, p.cert = selfSigned(t, "test idp")
	mux := http.NewServeMux()
	p.ts = httptest.NewTLSServer(mux)
	t.Cleanup(p.ts.Close)
	base, _ := url.Parse(p.ts.URL)
	p.idp = &saml.IdentityProvider{Key: p.key, Certificate: p.cert, MetadataURL: *base.JoinPath("metadata"),
		SSOURL: *base.JoinPath("sso"), ServiceProviderProvider: p, SessionProvider: p, AssertionMaker: p}
	p.idp.LogoutURL = *base.JoinPath("slo")
	mux.HandleFunc("/sso", p.idp.ServeSSO)
	mux.HandleFunc("/idp-initiated", func(w http.ResponseWriter, r *http.Request) {
		p.idp.ServeIDPInitiated(w, r, p.sp, r.URL.Query().Get("relay"))
	})
	mux.HandleFunc("/slo", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.slo = append(p.slo, r.URL.RawQuery)
		p.mu.Unlock()
		_, _ = io.WriteString(w, "signed out at the IdP")
	})
	return p
}

// metadata is the IdP's metadata, as an administrator would give it.
func (p *samlIdP) metadata() string {
	b, err := xml.Marshal(p.idp.Metadata())
	if err != nil {
		p.t.Fatal(err)
	}
	return string(b)
}

func (p *samlIdP) signIn(s saml.Session, extra ...saml.Attribute) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s.ID == "" {
		s.ID = "s1"
	}
	if s.Index == "" {
		s.Index = "idx-" + s.ID
	}
	s.CreateTime, s.ExpireTime = time.Now(), time.Now().Add(time.Hour)
	p.session, p.extra = &s, extra
}

func (p *samlIdP) GetSession(_ http.ResponseWriter, _ *http.Request, req *saml.IdpAuthnRequest) *saml.Session {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.forced = req.Request.ForceAuthn != nil && *req.Request.ForceAuthn
	return p.session
}

func (p *samlIdP) MakeAssertion(req *saml.IdpAuthnRequest, s *saml.Session) error {
	if err := (saml.DefaultAssertionMaker{}).MakeAssertion(req, s); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.extra) > 0 {
		st := &req.Assertion.AttributeStatements[0]
		st.Attributes = append(st.Attributes, p.extra...)
	}
	return nil
}

// GetServiceProvider is Hagane's SP metadata, from Hagane.
func (p *samlIdP) GetServiceProvider(_ *http.Request, id string) (*saml.EntityDescriptor, error) {
	if id != p.sp {
		return nil, io.EOF
	}
	resp, err := p.ts.Client().Get(p.sp)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var ed saml.EntityDescriptor
	if err := xml.NewDecoder(resp.Body).Decode(&ed); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.plain {
		for i := range ed.SPSSODescriptors {
			d := &ed.SPSSODescriptors[i]
			var keep []saml.KeyDescriptor
			for _, k := range d.KeyDescriptors {
				if k.Use != "encryption" {
					keep = append(keep, k)
				}
			}
			d.KeyDescriptors = keep
		}
	}
	return &ed, nil
}

const samlPID = "88888888-8888-4888-8888-888888888888"

// withSAML adds SAML provider acme-saml for enterprise acme, on which
// alice is linked as NameID alice@acme.example.
func (h *harness) withSAML(claim string) *samlIdP {
	h.t.Helper()
	p := startSAMLIdP(h.t)
	p.sp = h.ts.URL + "/login/acme-saml/saml/metadata"
	if _, err := h.db.Super.Exec(ctx, `INSERT INTO identity_providers (id, enterprise_id, slug, kind, issuer, client_id, scopes,
			subject_claim, saml_metadata)
		VALUES ($1, $2, 'acme-saml', 'saml', $3, '', '{}', $4, $5)`,
		samlPID, fixture.EnterpriseAcme, p.idp.MetadataURL.String(), claim, p.metadata()); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.db.Super.Exec(ctx, `INSERT INTO external_identities (provider_id, subject, principal_id)
		VALUES ($1, 'alice@acme.example', $2)`, samlPID, fixture.Alice); err != nil {
		h.t.Fatal(err)
	}
	return p
}

var formField = regexp.MustCompile(`name="(SAMLResponse|RelayState)" value="([^"]*)"`)
var formAction = regexp.MustCompile(`action="([^"]*)"`)

// samlStart begins a SAML sign-in in b and returns the IdP's answer: the
// form the browser would post, and where to.
func (h *harness) samlStart(b *http.Client, returnTo string) (action string, form url.Values) {
	h.t.Helper()
	return h.samlFrom(b, "/login/acme-saml?return_to="+url.QueryEscape(returnTo))
}

// samlFrom is samlStart from path.
func (h *harness) samlFrom(b *http.Client, path string) (action string, form url.Values) {
	h.t.Helper()
	resp, err := b.Get(h.ts.URL + path)
	if err != nil {
		h.t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		h.t.Fatalf("the IdP answered %d: %s", resp.StatusCode, body)
	}
	form = url.Values{}
	for _, m := range formField.FindAllSubmatch(body, -1) {
		form.Set(string(m[1]), html.UnescapeString(string(m[2])))
	}
	a := formAction.FindSubmatch(body)
	if a == nil || form.Get("SAMLResponse") == "" {
		h.t.Fatalf("no response form: %s", body)
	}
	return html.UnescapeString(string(a[1])), form
}

func (h *harness) samlPost(b *http.Client, action string, form url.Values) (*http.Response, string) {
	h.t.Helper()
	resp, err := b.PostForm(action, form)
	if err != nil {
		h.t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(body)
}

func persistent(nameID string) saml.Session {
	return saml.Session{NameID: nameID, NameIDFormat: string(saml.PersistentNameIDFormat), UserName: "alice",
		UserCommonName: "Alice Liddell", UserEmail: "alice@acme.example"}
}

func TestSAMLSignIn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := h.withSAML("nameid")
	b := h.browser()
	p.signIn(persistent("alice@acme.example"))
	action, form := h.samlStart(b, widgets)
	if action != h.ts.URL+"/login/acme-saml/saml/acs" {
		t.Fatalf("the IdP posts to %s", action)
	}
	resp, body := h.samlPost(b, action, form)
	if resp.StatusCode != 200 || resp.Request.URL.Path != widgets {
		t.Fatalf("sign-in ended at %s with %d: %s", resp.Request.URL, resp.StatusCode, body)
	}
	ev, login, detail := h.lastAuth()
	if ev != "auth.login" || login != "alice" || !strings.Contains(detail, `"subject": "alice@acme.example"`) ||
		!strings.Contains(detail, "PasswordProtectedTransport") {
		t.Fatalf("audit: %s %s %s", ev, login, detail)
	}
	var email string
	if err := h.db.Super.QueryRow(ctx, `SELECT coalesce(email, '') FROM external_identities WHERE provider_id = $1`, samlPID).Scan(&email); err != nil {
		t.Fatal(err)
	}
	if email != "alice@acme.example" {
		t.Fatalf("email %q", email)
	}
	// A SAML sign-in makes the gitdb account, as an OIDC one does.
	h.wantGitdb("alice", fixture.Alice)

	// The same answer again: its state was used.
	resp, _ = h.samlPost(b, action, form)
	if resp.StatusCode != 403 {
		t.Fatalf("a replayed answer: %d", resp.StatusCode)
	}

	// An answer posted to a browser that didn't start the sign-in.
	p.signIn(persistent("alice@acme.example"))
	action, form = h.samlStart(h.browser(), "/")
	other := h.browser()
	if resp, _ := h.samlPost(other, action, form); resp.StatusCode != 403 {
		t.Fatalf("another browser's answer: %d", resp.StatusCode)
	}
	if ev, _, detail := h.lastAuth(); ev != "auth.login.failed" || !strings.Contains(detail, "state_mismatch") {
		t.Fatalf("audit: %s %s", ev, detail)
	}
}

func TestSAMLRefusals(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := h.withSAML("nameid")

	refused := func(what, reason string, tamper func(url.Values)) {
		t.Helper()
		b := h.browser()
		action, form := h.samlStart(b, "/")
		if tamper != nil {
			tamper(form)
		}
		resp, body := h.samlPost(b, action, form)
		if resp.StatusCode != 403 {
			t.Fatalf("%s: %d %s", what, resp.StatusCode, body)
		}
		if ev, _, detail := h.lastAuth(); ev != "auth.login.failed" || !strings.Contains(detail, `"reason": "`+reason+`"`) {
			t.Fatalf("%s: audit %s %s", what, ev, detail)
		}
	}

	// A signed answer someone changed: bob isn't who the IdP said.
	p.plain = true
	p.signIn(persistent("alice@acme.example"))
	refused("tampered", "bad_assertion", func(f url.Values) {
		x, _ := base64.StdEncoding.DecodeString(f.Get("SAMLResponse"))
		x = bytes.ReplaceAll(x, []byte("alice@acme.example</saml:NameID>"), []byte("bob@acme.example</saml:NameID>"))
		f.Set("SAMLResponse", base64.StdEncoding.EncodeToString(x))
	})
	// An artifact isn't taken.
	refused("artifact", "bad_assertion", func(f url.Values) { f.Del("SAMLResponse"); f.Set("SAMLart", "AAQAAA") })
	// A transient NameID is nobody's subject.
	p.signIn(saml.Session{NameID: "x7", NameIDFormat: string(saml.TransientNameIDFormat), UserName: "alice"})
	refused("transient", "no_subject", nil)
	// An unknown subject, without auto-provisioning.
	p.signIn(persistent("carol@acme.example"))
	refused("unknown", "unknown_user", nil)

	// Signed with a key the metadata doesn't name.
	p.signIn(persistent("alice@acme.example"))
	key, cert := selfSigned(t, "impostor")
	good, goodCert := p.idp.Key, p.idp.Certificate
	p.idp.Key, p.idp.Certificate = key, cert
	refused("other key", "bad_assertion", nil)
	p.idp.Key, p.idp.Certificate = good, goodCert
	p.plain = false

	// A required authentication context the assertion lacks.
	if _, err := h.db.Super.Exec(ctx, `UPDATE identity_providers SET required_acr = '{urn:example:mfa}' WHERE id = $1`, samlPID); err != nil {
		t.Fatal(err)
	}
	refused("acr", "acr_insufficient", nil)
	p.signIn(saml.Session{NameID: "alice@acme.example", NameIDFormat: string(saml.PersistentNameIDFormat), UserName: "alice",
		AuthnContextClassRef: "urn:example:mfa"})
	b := h.browser()
	action, form := h.samlStart(b, widgets)
	if resp, body := h.samlPost(b, action, form); resp.StatusCode != 200 {
		t.Fatalf("with the required context: %d %s", resp.StatusCode, body)
	}

	// Each assertion signs in once.
	var fresh bool
	for i, want := range []bool{true, false} {
		if err := h.db.App.QueryRow(ctx, `SELECT hagane_saml_consume($1, $2, now() + interval '5 minutes', now())`,
			samlPID, bytes.Repeat([]byte{7}, 32)).Scan(&fresh); err != nil {
			t.Fatal(err)
		}
		if fresh != want {
			t.Fatalf("consume %d: %v", i, fresh)
		}
	}
}

func TestSAMLAttributeSubject(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := h.withSAML("employeeNumber")
	if _, err := h.db.Super.Exec(ctx, `UPDATE external_identities SET subject = 'E1001' WHERE provider_id = $1`, samlPID); err != nil {
		t.Fatal(err)
	}
	// The NameID is transient: the attribute is the subject.
	p.signIn(saml.Session{NameID: "x7", NameIDFormat: string(saml.TransientNameIDFormat), UserName: "alice"},
		saml.Attribute{Name: "employeeNumber", Values: []saml.AttributeValue{{Type: "xs:string", Value: "E1001"}}})
	b := h.browser()
	action, form := h.samlStart(b, widgets)
	resp, body := h.samlPost(b, action, form)
	if resp.StatusCode != 200 || resp.Request.URL.Path != widgets {
		t.Fatalf("sign-in ended at %s with %d: %s", resp.Request.URL, resp.StatusCode, body)
	}
}

func TestSAMLMetadata(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := h.withSAML("nameid")
	resp, err := h.browser().Get(p.sp)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var ed saml.EntityDescriptor
	if err := xml.NewDecoder(resp.Body).Decode(&ed); err != nil {
		t.Fatal(err)
	}
	if ed.EntityID != p.sp || len(ed.SPSSODescriptors) != 1 ||
		ed.SPSSODescriptors[0].AssertionConsumerServices[0].Location != h.ts.URL+"/login/acme-saml/saml/acs" {
		t.Fatalf("metadata %+v", ed)
	}
	// An OIDC provider has none, and its callback isn't SAML's.
	if got := h.get(h.browser(), "/login/acme/saml/metadata"); got != 404 {
		t.Fatalf("an OIDC provider's SAML metadata: %d", got)
	}
	if got := h.get(h.browser(), "/login/acme-saml/callback"); got != 404 {
		t.Fatalf("a SAML provider's OIDC callback: %d", got)
	}
	if _, err := samlmeta.Parse([]byte(p.metadata())); err != nil {
		t.Fatal(err)
	}
}
