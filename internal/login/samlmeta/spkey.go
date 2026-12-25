package samlmeta

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"math/big"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/secrets"
)

// A SAML provider's own service-provider keys (00178) are RSA-2048, with a
// self-signed certificate, the private key sealed.

// SPKeyAAD binds a sealed key to its provider and id.
func SPKeyAAD(provider, kid uuid.UUID) string {
	return secrets.AAD("saml_sp_keys", "sealed_key", provider.String()+":"+kid.String())
}

// NewSPKey makes a key and its self-signed certificate, valid for 10
// years, and seals the key for provider: what a provider's first key, or a
// rotation, stores.
func NewSPKey(ctx context.Context, seal secrets.Sealer, provider uuid.UUID, slug string, now time.Time) (kid uuid.UUID, sealed string, cert []byte, err error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return uuid.Nil, "", nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return uuid.Nil, "", nil, err
	}
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "Hagane SAML service provider " + slug},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment}
	if cert, err = x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k); err != nil {
		return uuid.Nil, "", nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return uuid.Nil, "", nil, err
	}
	kid = uuid.New()
	if sealed, err = seal.Seal(ctx, base64.StdEncoding.EncodeToString(der), SPKeyAAD(provider, kid)); err != nil {
		return uuid.Nil, "", nil, err
	}
	return kid, sealed, cert, nil
}

// KeyOverlap is how long a rotated-out key still decrypts, and stays in
// the metadata (00178's hagane_saml_sp_keys).
const KeyOverlap = 7 * 24 * time.Hour

// SLOPath is a provider's single logout endpoint, under Hagane's URL.
func SLOPath(slug string) string { return "/login/" + slug + "/saml/slo" }
