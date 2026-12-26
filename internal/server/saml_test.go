package server_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/xml"
	"math/big"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/crewjam/saml"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// idpMetadata is a SAML IdP's metadata at entity, signing with a new key.
func idpMetadata(t *testing.T, entity, sso string) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "idp"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	mu, _ := url.Parse(entity)
	su, _ := url.Parse(sso)
	b, err := xml.Marshal((&saml.IdentityProvider{Key: key, Certificate: cert, MetadataURL: *mu, SSOURL: *su}).Metadata())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEnterpriseSAML(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	md := idpMetadata(t, "https://idp.acme.example/saml", "https://idp.acme.example/sso")

	saml := ptr(client.IdpKindSaml)
	for what, b := range map[string]client.CreateEnterpriseIdentityProvider{
		"no metadata":         {Slug: "x", Kind: saml},
		"not metadata":        {Slug: "x", Kind: saml, SamlMetadata: ptr("<html/>")},
		"an http SSO":         {Slug: "x", Kind: saml, SamlMetadata: ptr(idpMetadata(t, "https://i.example", "http://i.example/sso"))},
		"a client id":         {Slug: "x", Kind: saml, SamlMetadata: &md, ClientId: ptr("c")},
		"scopes":              {Slug: "x", Kind: saml, SamlMetadata: &md, Scopes: &[]string{"openid"}},
		"another issuer":      {Slug: "x", Kind: saml, SamlMetadata: &md, Issuer: ptr("https://other.example")},
		"OIDC with metadata":  {Slug: "x", Issuer: ptr("https://idp.example"), ClientId: ptr("c"), SamlMetadata: &md},
		"OIDC with no client": {Slug: "x", Issuer: ptr("https://idp.example")},
	} {
		c, err := alice.CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", b)
		want(t, what, c, err, 400)
	}
	c, err := alice.CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", client.CreateEnterpriseIdentityProvider{
		Slug: "acme-saml", Kind: saml, SamlMetadata: &md, DisplayName: ptr("Acme SAML")})
	want(t, "add a SAML provider", c, err, 201)
	p := c.JSON201
	if p.Issuer != "https://idp.acme.example/saml" || p.SubjectClaim != "nameid" || len(p.Scopes) != 0 ||
		p.CallbackPath != "/login/acme-saml/saml/acs" || p.Saml == nil || p.Saml.SsoUrl != "https://idp.acme.example/sso" ||
		len(p.Saml.Certificates) != 1 || len(p.Saml.Certificates[0].Sha256) != 64 ||
		!strings.HasSuffix(p.Saml.SpEntityId, "/login/acme-saml/saml/metadata") || !strings.HasSuffix(p.Saml.AcsUrl, "/login/acme-saml/saml/acs") {
		t.Fatalf("provider %+v %+v", p, p.Saml)
	}
	c, err = alice.CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", client.CreateEnterpriseIdentityProvider{
		Slug: "acme-saml-2", Kind: saml, SamlMetadata: &md})
	want(t, "the same entity again", c, err, 409)

	// A new signing certificate: new metadata for the same entity.
	md2 := idpMetadata(t, "https://idp.acme.example/saml", "https://idp.acme.example/sso2")
	u, err := alice.UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "acme-saml", client.UpdateEnterpriseIdentityProvider{SamlMetadata: &md2})
	want(t, "rotate the certificate", u, err, 200)
	if u.JSON200.Saml.SsoUrl != "https://idp.acme.example/sso2" || u.JSON200.Saml.Certificates[0].Sha256 == p.Saml.Certificates[0].Sha256 {
		t.Fatalf("provider %+v", u.JSON200.Saml)
	}
	other := idpMetadata(t, "https://other.example/saml", "https://other.example/sso")
	u, err = alice.UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "acme-saml", client.UpdateEnterpriseIdentityProvider{SamlMetadata: &other})
	want(t, "another entity's metadata", u, err, 400)
	u, err = alice.UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "acme-saml", client.UpdateEnterpriseIdentityProvider{ClientSecret: ptr("s")})
	want(t, "a client secret", u, err, 400)

	l, err := alice.ListEnterpriseIdentityProvidersWithResponse(ctx, "acme")
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].Saml == nil || l.JSON200.Items[0].Saml.SsoUrl != "https://idp.acme.example/sso2" {
		t.Fatalf("providers %+v", l.JSON200.Items)
	}
	// An org can require it, as any provider.
	o, err := alice.SetOrgSsoWithResponse(ctx, "acme", "acme", client.SetOrgSSO{IdentityProvider: "acme-saml"})
	want(t, "require it", o, err, 200)
}

func TestEnterpriseSAMLOptionsAndKeys(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	md := idpMetadata(t, "https://idp.acme.example/saml", "https://idp.acme.example/sso")
	c, err := alice.CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", client.CreateEnterpriseIdentityProvider{
		Slug: "acme-saml", Kind: ptr(client.IdpKindSaml), SamlMetadata: &md, SamlRequireEncryptedAssertions: ptr(true)})
	want(t, "add", c, err, 201)
	s := c.JSON201.Saml
	if s.AllowIdpInitiated || !s.RequireEncryptedAssertions || s.SloUrl != "" || !strings.HasSuffix(s.SpSloUrl, "/login/acme-saml/saml/slo") ||
		len(s.SpCertificates) != 0 {
		t.Fatalf("provider %+v", s)
	}
	o, err := alice.CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", client.CreateEnterpriseIdentityProvider{
		Slug: "acme-oidc", Issuer: ptr("https://idp.example"), ClientId: ptr("c"), SamlAllowIdpInitiated: ptr(true)})
	want(t, "an OIDC provider with SAML options", o, err, 400)

	u, err := alice.UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "acme-saml", client.UpdateEnterpriseIdentityProvider{
		SamlAllowIdpInitiated: ptr(true)})
	want(t, "allow IdP-initiated", u, err, 200)
	if s := u.JSON200.Saml; !s.AllowIdpInitiated || !s.RequireEncryptedAssertions {
		t.Fatalf("provider %+v", s)
	}
	u, err = alice.UpdateEnterpriseIdentityProviderWithResponse(ctx, "acme", "acme-saml", client.UpdateEnterpriseIdentityProvider{
		SamlRequireEncryptedAssertions: ptr(false)})
	want(t, "encryption optional", u, err, 200)
	if s := u.JSON200.Saml; !s.AllowIdpInitiated || s.RequireEncryptedAssertions {
		t.Fatalf("provider %+v", s)
	}

	// Rotating makes the first key, then a second; the first stays listed
	// until it retires.
	r, err := alice.RotateEnterpriseIdpSamlKeyWithResponse(ctx, "acme", "acme-saml")
	want(t, "rotate", r, err, 200)
	if k := r.JSON200.Saml.SpCertificates; len(k) != 1 || k[0].RetiresAt != nil || !strings.HasPrefix(k[0].Pem, "-----BEGIN CERTIFICATE-----") ||
		len(k[0].Sha256) != 64 {
		t.Fatalf("keys %+v", k)
	}
	first := r.JSON200.Saml.SpCertificates[0].Sha256
	r, err = alice.RotateEnterpriseIdpSamlKeyWithResponse(ctx, "acme", "acme-saml")
	want(t, "rotate again", r, err, 200)
	k := r.JSON200.Saml.SpCertificates
	if len(k) != 2 || k[0].RetiresAt != nil || k[1].Sha256 != first || k[1].RetiresAt == nil ||
		k[1].RetiresAt.Sub(fixture.Now) != 7*24*time.Hour {
		t.Fatalf("keys %+v", k)
	}
	var sealed string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT sealed_key FROM saml_sp_keys WHERE retired_at IS NULL`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "PRIVATE") || len(sealed) < 100 {
		t.Fatalf("sealed %q", sealed[:min(len(sealed), 30)])
	}
	var audited int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'idp.samlkey.rotated'`).Scan(&audited); err != nil || audited != 2 {
		t.Fatalf("audited %d (%v)", audited, err)
	}

	// Only owners; only SAML providers.
	bob := h.as(fixture.TokenBob)
	r, err = bob.RotateEnterpriseIdpSamlKeyWithResponse(ctx, "acme", "acme-saml")
	want(t, "bob rotates", r, err, 403)
	_, err = h.srv.DB.Super.Exec(ctx, `INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id)
		VALUES ($1, 'acme-o', 'https://o.example', 'c')`, fixture.EnterpriseAcme)
	if err != nil {
		t.Fatal(err)
	}
	r, err = alice.RotateEnterpriseIdpSamlKeyWithResponse(ctx, "acme", "acme-o")
	want(t, "an OIDC provider", r, err, 400)

	// A provider whose IdP wants signed requests is taken with a secret
	// store.
	signed := strings.Replace(idpMetadata(t, "https://idp2.acme.example/saml", "https://idp2.acme.example/sso"),
		"<IDPSSODescriptor ", `<IDPSSODescriptor WantAuthnRequestsSigned="true" `, 1)
	c, err = alice.CreateEnterpriseIdentityProviderWithResponse(ctx, "acme", client.CreateEnterpriseIdentityProvider{
		Slug: "acme-saml-signed", Kind: ptr(client.IdpKindSaml), SamlMetadata: &signed})
	want(t, "wants signed requests", c, err, 201)
}
