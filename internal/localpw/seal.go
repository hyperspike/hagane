package localpw

import (
	"net/url"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/secrets"
)

// SecretAAD binds a local account's sealed TOTP secret, and one being
// set up, to the account (00629 local_totp.secret).
func SecretAAD(principal uuid.UUID) string {
	return secrets.AAD("local_totp", "secret", principal.String())
}

// Issuer is what an authenticator app lists an account under: Hagane,
// and the host of its base URL when it has one.
func Issuer(baseURL string) string {
	if u, err := url.Parse(baseURL); err == nil && u.Hostname() != "" {
		return "Hagane (" + u.Hostname() + ")"
	}
	return "Hagane"
}
