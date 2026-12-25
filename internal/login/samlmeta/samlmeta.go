// Package samlmeta reads a SAML identity provider's metadata: what Hagane,
// the service provider, needs of it to sign people in. Both the sign-in
// routes and the API that sets a provider up read it here, so what the API
// accepts is what sign-in can use.
package samlmeta

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/crewjam/saml"
	"github.com/crewjam/saml/samlsp"
)

// MaxSize is the most metadata Hagane keeps (the store's limit).
const MaxSize = 200000

// SPPaths are where Hagane is the service provider to a SAML provider,
// under its base URL: its entity ID (which is also its metadata) and its
// assertion consumer service.
func SPPaths(slug string) (entityID, acs string) {
	base := "/login/" + slug + "/saml"
	return base + "/metadata", base + "/acs"
}

// IdP is a SAML identity provider, as its metadata describes it.
type IdP struct {
	// EntityID is the IdP's entity ID: a provider's issuer.
	EntityID string
	// SSOURL is where AuthnRequests go, by the HTTP-Redirect binding.
	SSOURL string
	// Certs are the certificates its responses may be signed with.
	Certs []*x509.Certificate
	// SLOURL is its HTTP-Redirect SingleLogoutService, "" for none: then
	// signing out is only Hagane's.
	SLOURL string
	// WantsSigned says it wants signed AuthnRequests, which only a
	// provider with its own key (a secret store to keep it in) sends.
	WantsSigned bool
	// Descriptor is the parsed metadata.
	Descriptor *saml.EntityDescriptor
}

// Cert describes one signing certificate, for people setting it up.
type Cert struct {
	Subject  string
	NotAfter time.Time
	SHA256   string
}

// Describe is c, for display.
func Describe(c *x509.Certificate) Cert {
	sum := sha256.Sum256(c.Raw)
	return Cert{Subject: c.Subject.String(), NotAfter: c.NotAfter.UTC(), SHA256: hex.EncodeToString(sum[:])}
}

// Parse reads metadata: one entity with an IDPSSODescriptor that takes
// AuthnRequests by HTTP-Redirect at an https URL, and at least one signing
// certificate.
func Parse(data []byte) (*IdP, error) {
	if len(data) == 0 {
		return nil, errors.New("the metadata is empty")
	}
	if len(data) > MaxSize {
		return nil, fmt.Errorf("the metadata is over %d bytes", MaxSize)
	}
	ed, err := samlsp.ParseMetadata(data)
	if err != nil {
		return nil, fmt.Errorf("the metadata doesn't parse: %w", err)
	}
	if ed.EntityID == "" || len(ed.EntityID) > 500 {
		return nil, errors.New("the metadata has no entityID (or one over 500 characters)")
	}
	if len(ed.IDPSSODescriptors) != 1 {
		return nil, errors.New("the metadata must describe one identity provider (one IDPSSODescriptor)")
	}
	d := ed.IDPSSODescriptors[0]
	p := &IdP{EntityID: ed.EntityID, Descriptor: ed,
		WantsSigned: d.WantAuthnRequestsSigned != nil && *d.WantAuthnRequestsSigned}
	for _, s := range d.SingleLogoutServices {
		if s.Binding == saml.HTTPRedirectBinding {
			if u, err := url.Parse(s.Location); err != nil || u.Scheme != "https" || u.Host == "" {
				return nil, errors.New("the identity provider's SingleLogoutService must be an https URL")
			}
			p.SLOURL = s.Location
			break
		}
	}
	for _, s := range d.SingleSignOnServices {
		if s.Binding == saml.HTTPRedirectBinding {
			p.SSOURL = s.Location
			break
		}
	}
	if p.SSOURL == "" {
		return nil, errors.New("the identity provider has no HTTP-Redirect SingleSignOnService")
	}
	if u, err := url.Parse(p.SSOURL); err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("the identity provider's SingleSignOnService must be an https URL")
	}
	for _, k := range d.KeyDescriptors {
		if k.Use != "" && k.Use != "signing" {
			continue
		}
		for _, x := range k.KeyInfo.X509Data.X509Certificates {
			der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(x.Data), ""))
			if err != nil {
				return nil, fmt.Errorf("a signing certificate isn't base64: %w", err)
			}
			c, err := x509.ParseCertificate(der)
			if err != nil {
				return nil, fmt.Errorf("a signing certificate doesn't parse: %w", err)
			}
			p.Certs = append(p.Certs, c)
		}
	}
	if len(p.Certs) == 0 {
		return nil, errors.New("the metadata has no signing certificate")
	}
	return p, nil
}
