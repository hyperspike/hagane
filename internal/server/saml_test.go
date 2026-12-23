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
