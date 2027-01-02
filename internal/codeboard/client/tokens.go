package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/shim"
)

// A device sign-in (hags auth login in a browser, RFC 8628) keeps an
// 8-hour access token and a refresh token in the config file. The access
// token is HAGANE_TOKEN, as a pasted one is; the others are:
const (
	// RefreshTokenVar is the refresh token, used once each.
	RefreshTokenVar = "HAGANE_REFRESH_TOKEN" // #nosec G101 -- the name of a config variable, not a credential
	// TokenExpiresVar is when HAGANE_TOKEN expires, RFC 3339.
	TokenExpiresVar = "HAGANE_TOKEN_EXPIRES" // #nosec G101 -- the name of a config variable, not a credential
	// DeviceIDVar is the device's id at Hagane (/user/devices).
	DeviceIDVar = "HAGANE_DEVICE_ID"
)

// renewBefore is how long before it expires a kept token is renewed.
const renewBefore = 15 * time.Minute

// Every process that sends the kept token renews it the same way: it
// takes the config file's lock, reads the file again, and renews only if
// what it finds still needs it, so two processes never trade one refresh
// token twice (which Hagane takes for a stolen copy, and ends the device).
//
// A token once kept for the device stays good to this process: Bearer
// answers the device's current one. So a session that started hours ago,
// with a token since renewed (and stopped), goes on working.

type keeper struct {
	mu   sync.Mutex
	path string
	ua   string
	hc   func(caFile string) (*http.Client, error)
	now  func() time.Time
	// The file as last read.
	mod  time.Time
	size int64
	env  map[string]string
	// seen is every token kept for a device, by the device's id.
	seen map[string]string
	// failed is the last failed renewal: no other for a minute.
	failed time.Time
}

var tokens = &keeper{}

// KeepTokens has this process renew the device token kept in the config
// file at path (DaemonPaths.Config). Without it, Bearer answers what it's
// given.
func KeepTokens(path, userAgent string) {
	tokens.mu.Lock()
	defer tokens.mu.Unlock()
	tokens.path, tokens.ua = path, userAgent
	tokens.mod, tokens.size, tokens.env = time.Time{}, 0, nil
	tokens.reload()
}

// Bearer is the token to send for token: the device's current one when
// token was ever the kept device token, renewed first when it's about to
// expire; otherwise token itself.
func Bearer(ctx context.Context, token string) string {
	return tokens.bearer(ctx, token)
}

func (k *keeper) clock() time.Time {
	if k.now != nil {
		return k.now()
	}
	return time.Now()
}

// reload reads the file again when it has changed. k.mu is held.
func (k *keeper) reload() {
	if k.path == "" {
		return
	}
	fi, err := os.Stat(k.path)
	if err != nil {
		k.env = nil
		return
	}
	if k.env != nil && fi.ModTime().Equal(k.mod) && fi.Size() == k.size {
		return
	}
	cfg, err := LoadDaemonConfig(k.path)
	if err != nil {
		return
	}
	k.mod, k.size, k.env = fi.ModTime(), fi.Size(), cfg.Env
	k.remember(cfg.Env)
}

func (k *keeper) remember(env map[string]string) {
	if env[DeviceIDVar] == "" || env["HAGANE_TOKEN"] == "" {
		return
	}
	if k.seen == nil {
		k.seen = map[string]string{}
	}
	k.seen[env["HAGANE_TOKEN"]] = env[DeviceIDVar]
}

func (k *keeper) bearer(ctx context.Context, token string) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.reload()
	dev := k.seen[token]
	if dev == "" || k.env[DeviceIDVar] != dev {
		return token // not the device's, or signed in again since
	}
	if !expiring(k.env, k.clock()) || k.clock().Sub(k.failed) < time.Minute {
		return k.env["HAGANE_TOKEN"]
	}
	if err := k.renew(ctx); err != nil {
		k.failed = k.clock()
		slog.Warn("hags: renewing the kept token", "err", err)
	}
	return k.env["HAGANE_TOKEN"]
}

func expiring(env map[string]string, now time.Time) bool {
	if env[RefreshTokenVar] == "" {
		return false
	}
	exp, err := time.Parse(time.RFC3339, env[TokenExpiresVar])
	return err != nil || exp.Sub(now) < renewBefore
}

// renew trades the refresh token under the file's lock. k.mu is held.
func (k *keeper) renew(ctx context.Context) error {
	unlock, err := shim.LockWait(k.path+".lock", 30*time.Second)
	if err != nil {
		return err
	}
	defer unlock()
	cfg, err := LoadDaemonConfig(k.path)
	if err != nil {
		return err
	}
	k.remember(cfg.Env)
	if !expiring(cfg.Env, k.clock()) {
		k.env = cfg.Env // another process renewed it
		return nil
	}
	hc := k.hc
	if hc == nil {
		hc = func(ca string) (*http.Client, error) {
			rt, err := TransportWithCA(ca)
			if err != nil {
				return nil, err
			}
			return &http.Client{Timeout: 30 * time.Second, Transport: rt}, nil
		}
	}
	c, err := hc(cfg.Env["HAGANE_CA_FILE"])
	if err != nil {
		return err
	}
	tok, err := RequestToken(ctx, c, cfg.Env["HAGANE_URL"], k.ua, url.Values{"grant_type": {"refresh_token"},
		"refresh_token": {cfg.Env[RefreshTokenVar]}})
	var oe *OAuthError
	if errors.As(err, &oe) && oe.Code == "invalid_grant" {
		// The device is signed out: forget its tokens, so the next command
		// says to sign in rather than failing on each one.
		cfg.Env = maps.Clone(cfg.Env)
		for _, v := range []string{"HAGANE_TOKEN", RefreshTokenVar, TokenExpiresVar, DeviceIDVar} {
			delete(cfg.Env, v)
		}
		if serr := SaveDaemonConfig(k.path, cfg); serr != nil {
			return serr
		}
		k.env = cfg.Env
		return fmt.Errorf("%w; run 'hags auth login' again", err)
	}
	if err != nil {
		return err
	}
	cfg.Env = maps.Clone(cfg.Env)
	maps.Copy(cfg.Env, tok.Env(k.clock()))
	if err := SaveDaemonConfig(k.path, cfg); err != nil {
		return err
	}
	k.env = cfg.Env
	k.remember(cfg.Env)
	if fi, err := os.Stat(k.path); err == nil {
		k.mod, k.size = fi.ModTime(), fi.Size()
	}
	return nil
}

// Token is a token response (RFC 6749 §5.1) from Hagane's /oauth/token.
type Token struct {
	AccessToken  string `json:"access_token"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	DeviceID     string `json:"device_id"`
}

// Env is the settings that keep t, at now.
func (t Token) Env(now time.Time) map[string]string {
	return map[string]string{"HAGANE_TOKEN": t.AccessToken, RefreshTokenVar: t.RefreshToken,
		TokenExpiresVar: now.Add(time.Duration(t.ExpiresIn) * time.Second).UTC().Format(time.RFC3339), DeviceIDVar: t.DeviceID}
}

// OAuthError is an RFC 6749 §5.2 error answer.
type OAuthError struct {
	Status      int
	Code        string `json:"error"`
	Description string `json:"error_description"`
}

func (e *OAuthError) Error() string {
	if e.Description != "" {
		return e.Description
	}
	return fmt.Sprintf("%d %s", e.Status, e.Code)
}

// PostForm posts form, with client_id hags, to base+path and decodes a
// 200 into out; any other answer is an *OAuthError.
func PostForm(ctx context.Context, c *http.Client, base, path, userAgent string, form url.Values, out any) error {
	form = maps.Clone(form)
	form.Set("client_id", "hags")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		oe := &OAuthError{Status: resp.StatusCode}
		if json.Unmarshal(body, oe) != nil || oe.Code == "" {
			oe.Code, oe.Description = "server_error", fmt.Sprintf("%s answered %d", base, resp.StatusCode)
		}
		return oe
	}
	return json.Unmarshal(body, out)
}

// RequestToken posts a token request to base's /oauth/token.
func RequestToken(ctx context.Context, c *http.Client, base, userAgent string, form url.Values) (Token, error) {
	var t Token
	if err := PostForm(ctx, c, base, "/oauth/token", userAgent, form, &t); err != nil {
		return Token{}, err
	}
	if t.AccessToken == "" || t.RefreshToken == "" {
		return Token{}, errors.New("hagane answered without a token")
	}
	return t, nil
}

// UpdateDaemonEnv changes the defaults in the config file at path under
// its lock, as a daemon does: a value of "" removes the variable.
func UpdateDaemonEnv(path string, env map[string]string) error {
	unlock, err := shim.LockWait(path+".lock", 30*time.Second)
	if err != nil {
		return err
	}
	defer unlock()
	cfg, err := LoadDaemonConfig(path)
	if err != nil {
		return err
	}
	next := maps.Clone(cfg.Env)
	if next == nil {
		next = map[string]string{}
	}
	for k, v := range env {
		if v == "" {
			delete(next, k)
		} else {
			next[k] = v
		}
	}
	cfg.Env = next
	return SaveDaemonConfig(path, cfg)
}
