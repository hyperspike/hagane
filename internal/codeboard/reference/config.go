// Package reference fetches public dependencies from their registries,
// verifies them against the registry's own checksums, and extracts their
// graphs, for the reference worker (docs/decisions/reference-graphs.md,
// "Accepted: fetch what lockfiles pin, and map through it").
//
// Archives are untrusted input even when their checksum matches: they are
// read in memory under size and path limits, and nothing in them is run.
package reference

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

// Ecosystems the worker knows. Go and Cargo are on by default.
const (
	EcosystemGo    = "go"
	EcosystemCargo = "cargo"
	EcosystemNPM   = "npm"
	EcosystemMaven = "maven"
	EcosystemNuGet = "nuget"
	EcosystemPyPI  = "pypi"
)

var ecosystems = []string{EcosystemGo, EcosystemCargo, EcosystemNPM, EcosystemMaven, EcosystemNuGet, EcosystemPyPI}

// DefaultRegistries are used when CODEBOARD_REFERENCE_REGISTRIES is unset.
var DefaultRegistries = map[string]string{
	EcosystemGo:    "https://proxy.golang.org",
	EcosystemCargo: "https://static.crates.io",
}

// DefaultGoSumDB is Go's public checksum database, with its verifier key
// (as cmd/go knows it).
const (
	DefaultGoSumDB    = "sum.golang.org"
	goSumDBKey        = "sum.golang.org+033de0ae+Ac4zctda0e5eza+HJyk9SxEdh+s3Ux18htTTAD8OuAn8"
	defaultGoSumDBURL = "https://sum.golang.org"
)

// Config is the reference worker's fetch configuration.
type Config struct {
	// Fetch turns public fetching on. Off, graphs already fetched stay
	// but no new version is fetched.
	Fetch bool
	// Registries maps an ecosystem to the registry (or mirror) base URL it
	// is fetched from. An ecosystem left out is not fetched.
	Registries map[string]string
	// GoSumDB is the Go checksum database: DefaultGoSumDB, "off" (trust
	// the proxy, marked on the graph), or "name+key+..." [URL] for a
	// mirror's own database, as GOSUMDB takes it.
	GoSumDB string
	// CargoIndex is the sparse index crates are verified against, for a
	// crates.io mirror (CODEBOARD_REFERENCE_CARGO_INDEX); empty means
	// crates.io's.
	CargoIndex string
	// HTTP, when set, makes every fetch (Hagane's egress client, which
	// refuses private addresses). Nil uses a plain client per fetcher.
	HTTP *http.Client
}

// client is c.HTTP, or a plain client with timeout.
func (c Config) client(timeout time.Duration) *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: timeout}
}

// Enabled reports whether ecosystem eco may be fetched.
func (c Config) Enabled(eco string) bool {
	_, ok := c.Registries[eco]
	return c.Fetch && ok
}

// ConfigFromEnv reads CODEBOARD_REFERENCE_FETCH (on, the default, or off),
// CODEBOARD_REFERENCE_REGISTRIES (eco=url,...; empty turns fetching off)
// and CODEBOARD_REFERENCE_GOSUMDB.
func ConfigFromEnv() (Config, error) {
	return parseConfig(os.LookupEnv)
}

// ConfigFrom is ConfigFromEnv reading the variables through lookup, by
// the same names: Hagane reads them under its own prefix.
func ConfigFrom(lookup func(string) (string, bool)) (Config, error) {
	return parseConfig(lookup)
}

func parseConfig(lookup func(string) (string, bool)) (Config, error) {
	c := Config{Fetch: true, Registries: map[string]string{}, GoSumDB: DefaultGoSumDB}
	if v, ok := lookup("CODEBOARD_REFERENCE_FETCH"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "", "on", "true", "1":
		case "off", "false", "0":
			c.Fetch = false
		default:
			return Config{}, fmt.Errorf("CODEBOARD_REFERENCE_FETCH: %q is not on or off", v)
		}
	}
	regs, set := lookup("CODEBOARD_REFERENCE_REGISTRIES")
	if !set {
		for k, v := range DefaultRegistries {
			c.Registries[k] = v
		}
	} else {
		for _, part := range strings.Split(regs, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			eco, raw, ok := strings.Cut(part, "=")
			eco = strings.TrimSpace(eco)
			if !ok || !slices.Contains(ecosystems, eco) {
				return Config{}, fmt.Errorf("CODEBOARD_REFERENCE_REGISTRIES: %q is not ecosystem=url (ecosystems: %s)", part, strings.Join(ecosystems, ", "))
			}
			u, err := registryURL(strings.TrimSpace(raw))
			if err != nil {
				return Config{}, fmt.Errorf("CODEBOARD_REFERENCE_REGISTRIES: %s: %w", eco, err)
			}
			c.Registries[eco] = u
		}
		if len(c.Registries) == 0 {
			c.Fetch = false
		}
	}
	if v, ok := lookup("CODEBOARD_REFERENCE_GOSUMDB"); ok && strings.TrimSpace(v) != "" {
		c.GoSumDB = strings.TrimSpace(v)
	}
	if v, ok := lookup("CODEBOARD_REFERENCE_CARGO_INDEX"); ok && strings.TrimSpace(v) != "" {
		u, err := registryURL(strings.TrimSpace(v))
		if err != nil {
			return Config{}, fmt.Errorf("CODEBOARD_REFERENCE_CARGO_INDEX: %w", err)
		}
		c.CargoIndex = u
	}
	return c, nil
}

// registryURL accepts an https URL (http only for loopback mirrors in
// tests and development), without query or fragment.
func registryURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", fmt.Errorf("%q is not a registry URL", raw)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && isLoopback(u.Hostname()):
	default:
		return "", fmt.Errorf("%q: registries must use https", raw)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
