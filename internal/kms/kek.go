// Package kms keeps an enterprise's data under a key of its own: a
// key-encryption key (KEK) in the customer's KMS (AWS KMS, Cloud KMS,
// Azure Key Vault), a named OpenBao Transit key, or the instance's secret
// store, wrapping data-encryption keys (DEKs) per org and per enterprise
// (docs/design/customer-kms.md). Revoking the KEK locks the tenant: every
// seal and open of its data fails with secrets.ErrTenantKeyUnavailable.
package kms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// KEK wraps and unwraps DEKs, each bound to its associated data.
type KEK interface {
	// Wrap returns dek wrapped under the key, bound to aad.
	Wrap(ctx context.Context, dek, aad []byte) ([]byte, error)
	// Unwrap returns what Wrap wrapped under the same aad.
	Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error)
}

// ErrRefused is the KMS saying no for good, rather than failing to
// answer: the key is disabled, scheduled for deletion, destroyed or gone,
// or Hagane may no longer use it. It makes the tenant unavailable at once.
var ErrRefused = errors.New("kms: the key refused")

// refused marks err as the KMS's refusal.
func refused(err error) error { return fmt.Errorf("%w: %w", ErrRefused, err) }

// Providers a KEK may be in. Instance is the instance's secret store: an
// enterprise doesn't choose it, removing its KEK leaves it.
const (
	AWS      = "aws"
	GCP      = "gcp"
	Azure    = "azure"
	OpenBao  = "openbao"
	Instance = "instance"
)

// Config says where an enterprise's KEK is and how to reach it. Nothing in
// it is a secret: credentials come from where Hagane runs (workload
// identity, IRSA, managed identity), and the fields name what to become.
type Config struct {
	Provider string `json:"-"`
	// Key is the key: an AWS KMS key or alias ARN; a Cloud KMS
	// projects/…/cryptoKeys/… name; a Key Vault key URL; an OpenBao
	// Transit key's name.
	Key string `json:"-"`
	// AWS: the role to assume, in the key's account, and its external id;
	// the region, by default the ARN's.
	RoleARN    string `json:"role_arn,omitempty"`
	ExternalID string `json:"external_id,omitempty"`
	Region     string `json:"region,omitempty"`
	// GCP: the service account to impersonate, in the key's project.
	ServiceAccount string `json:"service_account,omitempty"`
	// Azure: the customer's tenant and the multi-tenant app in it that
	// Hagane federates into with its workload identity.
	TenantID string `json:"tenant_id,omitempty"`
	ClientID string `json:"client_id,omitempty"`
}

// Options is the config's options, as tenant_keys.options keeps them.
func (c Config) Options() []byte {
	b, _ := json.Marshal(c)
	return b
}

// ParseConfig is a Config from tenant_keys' columns.
func ParseConfig(provider, key string, options []byte) (Config, error) {
	var c Config
	if len(options) > 0 {
		if err := json.Unmarshal(options, &c); err != nil {
			return Config{}, fmt.Errorf("kms: options: %w", err)
		}
	}
	c.Provider, c.Key = provider, key
	return c, nil
}

// Check says what is wrong with c, before any KMS is asked.
func (c Config) Check() error {
	bad := func(f string, a ...any) error { return fmt.Errorf("kms: "+f, a...) }
	set := func(names ...string) error {
		for _, n := range names {
			var v string
			switch n {
			case "role_arn":
				v = c.RoleARN
			case "external_id":
				v = c.ExternalID
			case "region":
				v = c.Region
			case "service_account":
				v = c.ServiceAccount
			case "tenant_id":
				v = c.TenantID
			case "client_id":
				v = c.ClientID
			}
			if v != "" {
				return bad("%s isn't for a %s key", n, c.Provider)
			}
		}
		return nil
	}
	switch c.Provider {
	case AWS:
		if !strings.HasPrefix(c.Key, "arn:") || len(strings.SplitN(c.Key, ":", 6)) != 6 {
			return bad("an AWS key is its ARN, arn:aws:kms:<region>:<account>:key/<id> or …:alias/<name>")
		}
		if c.ExternalID != "" && c.RoleARN == "" {
			return bad("external_id needs role_arn")
		}
		if c.RoleARN != "" && !strings.HasPrefix(c.RoleARN, "arn:") {
			return bad("role_arn is a role's ARN")
		}
		return set("service_account", "tenant_id", "client_id")
	case GCP:
		p := strings.Split(c.Key, "/")
		if len(p) != 8 || p[0] != "projects" || p[2] != "locations" || p[4] != "keyRings" || p[6] != "cryptoKeys" {
			return bad("a Cloud KMS key is projects/<p>/locations/<l>/keyRings/<r>/cryptoKeys/<k>")
		}
		if c.ServiceAccount != "" && !strings.Contains(c.ServiceAccount, "@") {
			return bad("service_account is a service account's email")
		}
		return set("role_arn", "external_id", "region", "tenant_id", "client_id")
	case Azure:
		if _, _, _, err := azureKeyURL(c.Key); err != nil {
			return err
		}
		if (c.TenantID == "") != (c.ClientID == "") {
			return bad("tenant_id and client_id go together")
		}
		return set("role_arn", "external_id", "region", "service_account")
	case OpenBao:
		if c.Key == "" || strings.ContainsAny(c.Key, "/: ") {
			return bad("an OpenBao key is a Transit key's name")
		}
		return set("role_arn", "external_id", "region", "service_account", "tenant_id", "client_id")
	case Instance:
		if c.Key != "" {
			return bad("the instance's store has no key name")
		}
		return set("role_arn", "external_id", "region", "service_account", "tenant_id", "client_id")
	}
	return bad("%q is not aws, gcp, azure or openbao", c.Provider)
}
