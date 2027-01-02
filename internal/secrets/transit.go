package secrets

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Transit seals with OpenBao's (or Vault's) Transit engine, over its HTTP
// API: the key never leaves OpenBao, and Hagane holds only ciphertext. The
// key is aes256-gcm96, created on first use; the associated data binds
// each value to its row. The token needs create and read on the key and
// encrypt and decrypt with it. Rotating the key in OpenBao leaves old
// values opening (Transit keeps old versions until min_decryption_version
// moves past them).
type Transit struct {
	addr, mount, key string
	token            func() (string, error)
	hc               *http.Client

	once    sync.Mutex
	ensured bool
}

// FileToken reads the token from path on each use, so a token an agent
// renews in place is picked up.
func FileToken(path string) func() (string, error) {
	return func() (string, error) {
		b, err := os.ReadFile(path) // #nosec G304 G703 -- the operator's Bao token file setting
		if err != nil {
			return "", err
		}
		t := strings.TrimSpace(string(b))
		if t == "" {
			return "", errors.New("secrets: the OpenBao token file is empty")
		}
		return t, nil
	}
}

// StaticToken is a fixed token, for tests.
func StaticToken(t string) func() (string, error) {
	return func() (string, error) { return t, nil }
}

// NewTransit is Transit at addr (https://bao:8200) on mount (default
// transit) with key (default hagane-secrets).
func NewTransit(addr, mount, key string, token func() (string, error)) *Transit {
	if mount == "" {
		mount = "transit"
	}
	if key == "" {
		key = "hagane-secrets"
	}
	return &Transit{addr: strings.TrimRight(addr, "/"), mount: strings.Trim(mount, "/"), key: key, token: token,
		hc: &http.Client{Timeout: 30 * time.Second}}
}

// Name implements Sealer.
func (t *Transit) Name() string { return "transit" }

// BaoClient is an HTTP client for OpenBao that trusts HAGANE_BAO_CA_FILE,
// a PEM bundle, in place of the system roots when it is set: a Bao whose
// certificate a private CA signs, such as one in the cluster.
func BaoClient(timeout time.Duration) (*http.Client, error) {
	return baoClient(timeout, os.Getenv("HAGANE_BAO_CA_FILE"))
}

func baoClient(timeout time.Duration, ca string) (*http.Client, error) {
	c := &http.Client{Timeout: timeout}
	if ca == "" {
		return c, nil
	}
	pem, err := os.ReadFile(ca) // #nosec G304 G703 -- the operator's HAGANE_BAO_CA_FILE
	if err != nil {
		return nil, fmt.Errorf("HAGANE_BAO_CA_FILE: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("HAGANE_BAO_CA_FILE: %s has no PEM certificates", ca)
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	c.Transport = t
	return c, nil
}

// transitFromEnv is NewTransit with BaoClient's client.
func transitFromEnv(addr, mount, key string, token func() (string, error)) (*Transit, error) {
	hc, err := BaoClient(30 * time.Second)
	if err != nil {
		return nil, err
	}
	t := NewTransit(addr, mount, key, token)
	t.hc = hc
	return t, nil
}

// ErrNotFound is OpenBao answering that the key (or path) isn't there.
var ErrNotFound = errors.New("secrets: transit: not found")

// ErrDenied is OpenBao refusing the token what it asked.
var ErrDenied = errors.New("secrets: transit: permission denied")

func (t *Transit) call(ctx context.Context, method, path string, in, out any) error {
	tok, err := t.token()
	if err != nil {
		return fmt.Errorf("secrets: OpenBao token: %w", err)
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, t.addr+"/v1/"+t.mount+"/"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-Vault-Token", tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.hc.Do(req)
	if err != nil {
		return fmt.Errorf("secrets: transit %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	// Transit answers a missing key with 404, or on encrypt and decrypt
	// with 400 "... key not found".
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode == http.StatusBadRequest && bytes.Contains(b, []byte("key not found"))) {
		return fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	if resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w: %s: %s", ErrDenied, path, strings.TrimSpace(string(b)))
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("secrets: transit %s: %s: %s", path, resp.Status, strings.TrimSpace(string(b)))
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// ensure creates the key the first time it's missing.
func (t *Transit) ensure(ctx context.Context) error {
	t.once.Lock()
	defer t.once.Unlock()
	if t.ensured {
		return nil
	}
	err := t.call(ctx, http.MethodGet, "keys/"+t.key, nil, nil)
	if errors.Is(err, ErrNotFound) {
		err = t.call(ctx, http.MethodPost, "keys/"+t.key, map[string]any{"type": "aes256-gcm96"}, nil)
	}
	if err != nil {
		return err
	}
	t.ensured = true
	return nil
}

// Check says whether OpenBao answers and the key is there (creating it),
// for startup.
func (t *Transit) Check(ctx context.Context) error { return t.ensure(ctx) }

// Seal implements Sealer.
func (t *Transit) Seal(ctx context.Context, plaintext, aad string) (string, error) {
	if err := t.ensure(ctx); err != nil {
		return "", err
	}
	var out struct {
		Data struct {
			Ciphertext string `json:"ciphertext"`
		} `json:"data"`
	}
	if err := t.call(ctx, http.MethodPost, "encrypt/"+t.key, map[string]any{
		"plaintext":       base64.StdEncoding.EncodeToString([]byte(plaintext)),
		"associated_data": base64.StdEncoding.EncodeToString([]byte(aad)),
	}, &out); err != nil {
		return "", err
	}
	if !strings.HasPrefix(out.Data.Ciphertext, "vault:v") {
		return "", errors.New("secrets: transit answered no ciphertext")
	}
	return Prefix + "transit:" + t.mount + "/" + t.key + ":" + out.Data.Ciphertext, nil
}

// Open implements Sealer.
func (t *Transit) Open(ctx context.Context, v, aad string) (string, error) {
	if !Sealed(v) {
		return v, nil
	}
	name, rest, err := backend(v)
	if err != nil {
		return "", err
	}
	if name != "transit" {
		return "", fmt.Errorf("secrets: sealed with %s, but the store is OpenBao Transit", name)
	}
	ref, ct, ok := strings.Cut(rest, ":")
	if !ok || ref != t.mount+"/"+t.key {
		return "", fmt.Errorf("secrets: sealed under transit key %s, not %s/%s", ref, t.mount, t.key)
	}
	var out struct {
		Data struct {
			Plaintext string `json:"plaintext"`
		} `json:"data"`
	}
	if err := t.call(ctx, http.MethodPost, "decrypt/"+t.key, map[string]any{
		"ciphertext":      ct,
		"associated_data": base64.StdEncoding.EncodeToString([]byte(aad)),
	}, &out); err != nil {
		return "", err
	}
	pt, err := base64.StdEncoding.DecodeString(out.Data.Plaintext)
	if err != nil {
		return "", errors.New("secrets: transit answered malformed plaintext")
	}
	return string(pt), nil
}
