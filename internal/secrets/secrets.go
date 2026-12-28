// Package secrets keeps the secrets Hagane must use, not just check, out
// of its database in the clear: an identity provider's client secret, an
// audit stream's HMAC key or Splunk token. Each is sealed under a key
// outside Postgres (OpenBao's Transit engine, or for development a key
// file) and bound to where it is stored (the associated data names the
// table, column and row), so a sealed value copied to another row, or a
// backup without the key, opens to nothing.
//
// A sealed value is "hgs1:<backend>:<ciphertext>". A value without the
// prefix is one stored before sealing (legacy plaintext): Open returns it
// as it is, and hagane secrets migrate seals it. AWS, GCP and Azure KMS
// are further backends, later.
package secrets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Prefix marks a sealed value.
const Prefix = "hgs1:"

// ErrNoStore is sealing with no secret store configured.
var ErrNoStore = errors.New("secrets: no secret store is configured (HAGANE_BAO_ADDR or HAGANE_SECRETS_KEY_FILE)")

// Sealer seals and opens secrets bound to aad.
type Sealer interface {
	// Seal returns plaintext sealed under aad, with Prefix.
	Seal(ctx context.Context, plaintext, aad string) (string, error)
	// Open returns what Seal sealed under the same aad; a value without
	// Prefix is legacy plaintext, returned as it is.
	Open(ctx context.Context, sealed, aad string) (string, error)
	// Name is the backend, as sealed values name it.
	Name() string
}

// AAD is the associated data for the secret in table.column of row id.
func AAD(table, column, id string) string {
	return "hagane:" + table + "." + column + ":" + id
}

// Sealed says v is a sealed value (not legacy plaintext).
func Sealed(v string) bool { return strings.HasPrefix(v, Prefix) }

// backend splits a sealed value into its backend and ciphertext.
func backend(v string) (name, ct string, err error) {
	rest, ok := strings.CutPrefix(v, Prefix)
	if !ok {
		return "", "", errors.New("secrets: not a sealed value")
	}
	name, ct, ok = strings.Cut(rest, ":")
	if !ok || name == "" || ct == "" {
		return "", "", errors.New("secrets: malformed sealed value")
	}
	return name, ct, nil
}

// None is no secret store: it seals nothing, and opens only legacy
// plaintext.
type None struct{}

// Seal implements Sealer.
func (None) Seal(context.Context, string, string) (string, error) { return "", ErrNoStore }

// Open implements Sealer.
func (None) Open(_ context.Context, v, _ string) (string, error) {
	if !Sealed(v) {
		return v, nil
	}
	return "", ErrNoStore
}

// Name implements Sealer.
func (None) Name() string { return "none" }

// FromEnv is the sealer the environment configures:
//   - HAGANE_BAO_ADDR: OpenBao (or Vault) Transit, with the token in
//     HAGANE_BAO_TOKEN_FILE (read on each use, so an agent can rotate it),
//     on HAGANE_BAO_TRANSIT_MOUNT (default transit), key
//     HAGANE_BAO_TRANSIT_KEY (default hagane-secrets), trusting
//     HAGANE_BAO_CA_FILE when Bao's certificate is a private CA's;
//   - else HAGANE_SECRETS_KEY_FILE: a 32-byte key file (hagane secrets
//     keygen), for development;
//   - else None.
func FromEnv() (Sealer, error) {
	if addr := os.Getenv("HAGANE_BAO_ADDR"); addr != "" {
		tf := os.Getenv("HAGANE_BAO_TOKEN_FILE")
		if tf == "" {
			return nil, errors.New("secrets: HAGANE_BAO_ADDR needs HAGANE_BAO_TOKEN_FILE")
		}
		return transitFromEnv(addr, os.Getenv("HAGANE_BAO_TRANSIT_MOUNT"), os.Getenv("HAGANE_BAO_TRANSIT_KEY"), FileToken(tf))
	}
	if kf := os.Getenv("HAGANE_SECRETS_KEY_FILE"); kf != "" {
		k, err := LoadKeyFile(kf)
		if err != nil {
			return nil, fmt.Errorf("secrets: HAGANE_SECRETS_KEY_FILE: %w", err)
		}
		return k, nil
	}
	return None{}, nil
}
