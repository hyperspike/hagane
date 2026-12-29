// Package passkey is Hagane's WebAuthn relying party: one, made from the
// server's base URL, for the API's passkey checks (internal/server) and
// for local accounts' sign-in and enrolment (internal/login), so that a
// passkey registered at either works at both.
package passkey

import (
	"errors"
	"net/url"

	"github.com/go-webauthn/webauthn/webauthn"
)

// ErrNoBaseURL is RelyingParty's answer without a base URL to name it by.
var ErrNoBaseURL = errors.New("passkeys: the server has no base URL, so no relying party")

// RelyingParty is the relying party for baseURL (https://hagane.example.com):
// its host is the RP ID, and its origin the only one taken.
func RelyingParty(baseURL string) (*webauthn.WebAuthn, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" {
		return nil, ErrNoBaseURL
	}
	return webauthn.New(&webauthn.Config{
		RPID:          u.Hostname(),
		RPDisplayName: "Hagane",
		RPOrigins:     []string{u.Scheme + "://" + u.Host},
	})
}
