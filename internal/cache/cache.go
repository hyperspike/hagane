// Package cache is Hagane's connection to Valkey (HAGANE_VALKEY_URL),
// shared by everything that needs state common to every Hagane process:
// first the rate limits' buckets.
//
// A standalone server and a cluster are both supported, and the client
// tells which it was given; a cluster can be given several seed addresses
// (?addr=host:port). valkeys:// is TLS, with HAGANE_VALKEY_CA_FILE for a
// private CA and HAGANE_VALKEY_CERT_FILE and HAGANE_VALKEY_KEY_FILE for a
// client certificate, re-read at each new connection so a rotated one is
// picked up. The password comes from the URL, or from
// HAGANE_VALKEY_PASSWORD_FILE, also re-read.
package cache

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/valkey-io/valkey-go"
)

// Cache is a Valkey client.
type Cache struct {
	Client valkey.Client
}

// Config is what FromEnv reads.
type Config struct {
	URL          string
	CAFile       string
	CertFile     string
	KeyFile      string
	PasswordFile string
}

// ConfigFromEnv reads the HAGANE_VALKEY_ settings.
func ConfigFromEnv() Config {
	return Config{URL: os.Getenv("HAGANE_VALKEY_URL"), CAFile: os.Getenv("HAGANE_VALKEY_CA_FILE"),
		CertFile: os.Getenv("HAGANE_VALKEY_CERT_FILE"), KeyFile: os.Getenv("HAGANE_VALKEY_KEY_FILE"),
		PasswordFile: os.Getenv("HAGANE_VALKEY_PASSWORD_FILE")}
}

// Open connects to cfg.URL and checks the server answers. With no URL it
// returns nil: there is no cache.
func Open(ctx context.Context, cfg Config) (*Cache, error) {
	if cfg.URL == "" {
		return nil, nil
	}
	opt, err := Options(cfg)
	if err != nil {
		return nil, err
	}
	c, err := valkey.NewClient(opt)
	if err != nil {
		return nil, fmt.Errorf("valkey: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.Do(pctx, c.B().Ping().Build()).Error(); err != nil {
		c.Close()
		return nil, fmt.Errorf("valkey: %w", err)
	}
	return &Cache{Client: c}, nil
}

// Options are the client's options for cfg.
func Options(cfg Config) (valkey.ClientOption, error) {
	opt, err := valkey.ParseURL(cfg.URL)
	if err != nil {
		return opt, err
	}
	// Nothing here reads through the client-side cache, and managed
	// services may refuse CLIENT TRACKING.
	opt.DisableCache = true
	opt.ClientName = "hagane"
	opt.Dialer.Timeout = 5 * time.Second
	opt.ConnWriteTimeout = 5 * time.Second
	if (cfg.CAFile != "" || cfg.CertFile != "") && opt.TLSConfig == nil {
		return opt, errors.New("HAGANE_VALKEY_CA_FILE and _CERT_FILE need a valkeys:// URL")
	}
	if opt.TLSConfig != nil {
		opt.TLSConfig.MinVersion = tls.VersionTLS12
		if cfg.CAFile != "" {
			pem, err := os.ReadFile(cfg.CAFile)
			if err != nil {
				return opt, fmt.Errorf("HAGANE_VALKEY_CA_FILE: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return opt, errors.New("HAGANE_VALKEY_CA_FILE has no PEM certificates")
			}
			opt.TLSConfig.RootCAs = pool
		}
		if (cfg.CertFile == "") != (cfg.KeyFile == "") {
			return opt, errors.New("HAGANE_VALKEY_CERT_FILE and HAGANE_VALKEY_KEY_FILE go together")
		}
		if cfg.CertFile != "" {
			if _, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile); err != nil {
				return opt, fmt.Errorf("HAGANE_VALKEY_CERT_FILE: %w", err)
			}
			certFile, keyFile := cfg.CertFile, cfg.KeyFile
			opt.TLSConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
				c, err := tls.LoadX509KeyPair(certFile, keyFile)
				return &c, err
			}
		}
	}
	if cfg.PasswordFile != "" {
		if opt.Password != "" {
			return opt, errors.New("HAGANE_VALKEY_PASSWORD_FILE and a password in HAGANE_VALKEY_URL are one too many")
		}
		if _, err := readSecret(cfg.PasswordFile); err != nil {
			return opt, fmt.Errorf("HAGANE_VALKEY_PASSWORD_FILE: %w", err)
		}
		user, file := opt.Username, cfg.PasswordFile
		opt.AuthCredentialsFn = func(valkey.AuthCredentialsContext) (valkey.AuthCredentials, error) {
			pw, err := readSecret(file)
			return valkey.AuthCredentials{Username: user, Password: pw}, err
		}
	}
	return opt, nil
}

func readSecret(path string) (string, error) {
	b, err := os.ReadFile(path)
	return strings.TrimSpace(string(b)), err
}

// Close closes the connections.
func (c *Cache) Close() { c.Client.Close() }

// Ping is whether Valkey answers.
func (c *Cache) Ping(ctx context.Context) error {
	return c.Client.Do(ctx, c.Client.B().Ping().Build()).Error()
}
