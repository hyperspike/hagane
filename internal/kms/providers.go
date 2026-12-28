package kms

import (
	"context"
	"errors"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	"google.golang.org/api/option"

	"github.com/hyperspike/hagane/internal/secrets"
)

// Providers opens KEKs from their configs.
type Providers struct {
	// Instance is the instance's secret store, for instance keys.
	Instance secrets.Sealer
	// BaoAddr, BaoMount and BaoToken reach the instance's OpenBao, for
	// openbao keys (HAGANE_BAO_ADDR, HAGANE_BAO_TRANSIT_MOUNT and
	// HAGANE_BAO_TOKEN_FILE).
	BaoAddr, BaoMount string
	BaoToken          func() (string, error)
	// AWSEndpoint overrides KMS's and STS's endpoints (LocalStack).
	AWSEndpoint string
	// AWSCredentials replace the default chain (tests).
	AWSCredentials aws.CredentialsProvider
	// GCP's and Azure's client options, for tests.
	GCP   []option.ClientOption
	Azure AzureOptions
	// Fake, when set, opens every key but instance keys (tests).
	Fake func(Config) (KEK, error)
}

// ProvidersFromEnv is the providers serve uses, around the instance's
// store.
func ProvidersFromEnv(instance secrets.Sealer) *Providers {
	p := &Providers{Instance: instance, BaoAddr: os.Getenv("HAGANE_BAO_ADDR"), BaoMount: os.Getenv("HAGANE_BAO_TRANSIT_MOUNT"),
		AWSEndpoint: os.Getenv("HAGANE_KMS_AWS_ENDPOINT")}
	if f := os.Getenv("HAGANE_BAO_TOKEN_FILE"); f != "" {
		p.BaoToken = secrets.FileToken(f)
	}
	return p
}

// Open is c's KEK. It asks no KMS anything: the first wrap or unwrap does.
func (p *Providers) Open(ctx context.Context, c Config) (KEK, error) {
	if err := c.Check(); err != nil {
		return nil, err
	}
	if p.Fake != nil && c.Provider != Instance {
		return p.Fake(c)
	}
	switch c.Provider {
	case AWS:
		return newAWS(ctx, c, p.AWSEndpoint, p.AWSCredentials)
	case GCP:
		return newGCP(ctx, c, p.GCP...)
	case Azure:
		return newAzure(c, p.Azure)
	case OpenBao:
		if p.BaoAddr == "" || p.BaoToken == nil {
			return nil, errors.New("kms: openbao keys need HAGANE_BAO_ADDR and HAGANE_BAO_TOKEN_FILE")
		}
		if c.Key == "hagane-secrets" {
			return nil, errors.New("kms: hagane-secrets is the instance's own key: name another")
		}
		return sealerKEK{secrets.NewTransit(p.BaoAddr, p.BaoMount, c.Key, p.BaoToken)}, nil
	case Instance:
		if p.Instance == nil {
			return nil, refused(secrets.ErrNoStore)
		}
		if _, ok := p.Instance.(secrets.None); ok {
			return nil, refused(secrets.ErrNoStore)
		}
		return sealerKEK{p.Instance}, nil
	}
	return nil, errors.New("kms: unknown provider")
}
