package login

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/login/samlmeta"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A SAML provider's own service-provider keys (00178): the current one
// signs Hagane's requests and decrypts encrypted assertions; one retired
// less than 7 days ago still decrypts. The private keys are sealed.

// spKey is one of a provider's keys, opened.
type spKey struct {
	id   uuid.UUID
	key  *rsa.PrivateKey
	cert *x509.Certificate
}

func openSPKey(ctx context.Context, seal secrets.Sealer, provider, kid uuid.UUID, sealed string, certDER []byte) (spKey, error) {
	v, err := seal.Open(ctx, sealed, samlmeta.SPKeyAAD(provider, kid))
	if err != nil {
		return spKey{}, err
	}
	der, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return spKey{}, err
	}
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return spKey{}, err
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return spKey{}, fmt.Errorf("saml sp key %s isn't RSA", kid)
	}
	c, err := x509.ParseCertificate(certDER)
	if err != nil {
		return spKey{}, err
	}
	return spKey{id: kid, key: rk, cert: c}, nil
}

// spKeys are the provider's keys that work, the current one first; its
// current one is made now if it has none. None, and no error, when there's no
// secret store to keep one in: the provider then works as before 00178,
// with unsigned requests and no encrypted assertions.
func (h *Handler) spKeys(ctx context.Context, provider uuid.UUID, slug string) ([]spKey, error) {
	rows, err := h.q.SAMLSPKeys(ctx, db.SAMLSPKeysParams{ProviderID: provider, At: h.now()})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || rows[0].Retired {
		kid, sealed, cert, err := samlmeta.NewSPKey(ctx, h.opt.Secrets, provider, slug, h.now())
		if errors.Is(err, secrets.ErrNoStore) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		r, err := h.q.SAMLSPKeyInit(ctx, db.SAMLSPKeyInitParams{ProviderID: provider, ID: kid, SealedKey: sealed, Certificate: cert, At: h.now()})
		if err != nil {
			return nil, err
		}
		rows = append([]db.SAMLSPKeysRow{{ID: r.ID, SealedKey: r.SealedKey, Certificate: r.Certificate}}, rows...)
	}
	var out []spKey
	for _, r := range rows {
		k, err := openSPKey(ctx, h.opt.Secrets, provider, r.ID, r.SealedKey, r.Certificate)
		if err != nil {
			if len(out) == 0 {
				return nil, err // the current one
			}
			slog.Warn("login: a retired saml sp key", "idp", slug, "key", r.ID, "err", err)
			continue
		}
		out = append(out, k)
	}
	return out, nil
}
