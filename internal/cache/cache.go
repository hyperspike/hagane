// Package cache is Hagane's connection to Valkey (HAGANE_VALKEY_URL),
// shared by everything that needs state common to every Hagane process,
// such as the rate limits' buckets, and its read-through cache of results
// that can be computed again (Results), on HAGANE_VALKEY_CACHE_URL when
// that is set and on HAGANE_VALKEY_URL otherwise
// (docs/design/caching.md).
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

// Config is what ConfigFromEnv reads.
type Config struct {
	// Env is the settings' prefix, for errors: HAGANE_VALKEY when empty.
	Env          string
	URL          string
	CAFile       string
	CertFile     string
	KeyFile      string
	PasswordFile string
}

// ConfigFromEnv reads the HAGANE_VALKEY_ settings.
func ConfigFromEnv() Config { return ConfigFromEnvPrefix("HAGANE_VALKEY") }

// ConfigFromEnvPrefix reads prefix's _URL, _CA_FILE, _CERT_FILE,
// _KEY_FILE and _PASSWORD_FILE.
func ConfigFromEnvPrefix(prefix string) Config {
	return Config{Env: prefix, URL: os.Getenv(prefix + "_URL"), CAFile: os.Getenv(prefix + "_CA_FILE"),
		CertFile: os.Getenv(prefix + "_CERT_FILE"), KeyFile: os.Getenv(prefix + "_KEY_FILE"),
		PasswordFile: os.Getenv(prefix + "_PASSWORD_FILE")}
}

func (cfg Config) env() string {
	if cfg.Env == "" {
		return "HAGANE_VALKEY"
	}
	return cfg.Env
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
	e := cfg.env()
	// Nothing here reads through the client-side cache, and managed
	// services may refuse CLIENT TRACKING.
	opt.DisableCache = true
	opt.ClientName = "hagane"
	opt.Dialer.Timeout = 5 * time.Second
	opt.ConnWriteTimeout = 5 * time.Second
	if (cfg.CAFile != "" || cfg.CertFile != "") && opt.TLSConfig == nil {
		return opt, fmt.Errorf("%s_CA_FILE and _CERT_FILE need a valkeys:// URL", e)
	}
	if opt.TLSConfig != nil {
		opt.TLSConfig.MinVersion = tls.VersionTLS12
		if cfg.CAFile != "" {
			pem, err := os.ReadFile(cfg.CAFile)
			if err != nil {
				return opt, fmt.Errorf("%s_CA_FILE: %w", e, err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return opt, fmt.Errorf("%s_CA_FILE has no PEM certificates", e)
			}
			opt.TLSConfig.RootCAs = pool
		}
		if (cfg.CertFile == "") != (cfg.KeyFile == "") {
			return opt, fmt.Errorf("%s_CERT_FILE and %s_KEY_FILE go together", e, e)
		}
		if cfg.CertFile != "" {
			if _, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile); err != nil {
				return opt, fmt.Errorf("%s_CERT_FILE: %w", e, err)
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
			return opt, fmt.Errorf("%s_PASSWORD_FILE and a password in %s_URL are one too many", e, e)
		}
		if _, err := readSecret(cfg.PasswordFile); err != nil {
			return opt, fmt.Errorf("%s_PASSWORD_FILE: %w", e, err)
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
	b, err := os.ReadFile(path) // #nosec G304 -- the operator's password file setting
	return strings.TrimSpace(string(b)), err
}

// Close closes the connections.
func (c *Cache) Close() { c.Client.Close() }

// Ping is whether Valkey answers.
func (c *Cache) Ping(ctx context.Context) error {
	return c.Client.Do(ctx, c.Client.B().Ping().Build()).Error()
}

// DeletePrefix deletes every key that starts with prefix, a page of a
// SCAN at a time, and says how many it deleted. In a cluster it walks each
// primary.
func (c *Cache) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	var n int64
	for _, node := range c.Client.Nodes() {
		var cursor uint64
		for {
			e, err := node.Do(ctx, node.B().Scan().Cursor(cursor).Match(prefix+"*").Count(1000).Build()).AsScanEntry()
			if err != nil {
				return n, err
			}
			for _, k := range e.Elements {
				d, err := c.Client.Do(ctx, c.Client.B().Unlink().Key(k).Build()).AsInt64()
				if err != nil {
					return n, err
				}
				n += d
			}
			if cursor = e.Cursor; cursor == 0 {
				break
			}
		}
	}
	return n, nil
}
