// Package dbsc is what Hagane's Device Bound Session Credentials need on
// both sides of the session (docs/design/step-up-ssf-dbsc.md §3), after
// the W3C WebAppSec draft (w3c.github.io/webappsec-dbsc): the challenge,
// the registration header, and the proof JWT the browser signs with its
// device's key. The endpoints are internal/login's; the check that a bound
// session's request carries a current bound cookie is internal/server's.
package dbsc

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
)

const (
	// Cookie is the short-lived cookie a bound session needs.
	Cookie = "__Host-dbsc"
	// CookieTTL is how long one lives: how long a stolen one is of use.
	CookieTTL = 10 * time.Minute
	// StartPath and RefreshPath are the registration and refresh
	// endpoints.
	StartPath   = "/login/dbsc/start"
	RefreshPath = "/login/dbsc/refresh"
	// bucket is how long a challenge is good for (and one more).
	bucket = 5 * time.Minute
)

// Algorithms are the proofs' signature algorithms Hagane takes, as the
// draft's browsers offer them.
var Algorithms = []jose.SignatureAlgorithm{jose.ES256, jose.RS256}

// Challenge is the challenge for the session whose secret is secret, at:
// derived, not kept, so offering registration writes nothing. It changes
// every five minutes; the previous one is taken too.
func Challenge(secret string, at time.Time) string {
	return challenge(secret, at.Unix()/int64(bucket/time.Second))
}

func challenge(secret string, b int64) string {
	key := sha256.Sum256([]byte("hagane dbsc " + secret))
	m := hmac.New(sha256.New, key[:])
	m.Write([]byte(strconv.FormatInt(b, 10)))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// ChallengeOK is whether jti is the session's challenge at or just before.
func ChallengeOK(secret, jti string, at time.Time) bool {
	b := at.Unix() / int64(bucket/time.Second)
	return jti != "" && (hmac.Equal([]byte(jti), []byte(challenge(secret, b))) ||
		hmac.Equal([]byte(jti), []byte(challenge(secret, b-1))))
}

// Registration is the Secure-Session-Registration header's value that
// offers the session whose secret is secret binding.
func Registration(secret string, at time.Time) string {
	return `(ES256 RS256);path="` + StartPath + `";challenge="` + Challenge(secret, at) + `"`
}

// ChallengeHeader is a refresh's Secure-Session-Challenge: sign this.
func ChallengeHeader(secret, session string, at time.Time) string {
	return `"` + Challenge(secret, at) + `";id="` + session + `"`
}

// Proof is a verified proof JWT's: its key (a registration's own) and jti.
type Proof struct {
	Key *jose.JSONWebKey
	Jti string
}

// Verify checks a Secure-Session-Response: with key nil, a registration,
// whose header carries the key; else a refresh, signed with key.
func Verify(token string, key *jose.JSONWebKey) (*Proof, bool) {
	jws, err := jose.ParseSigned(strings.TrimSpace(token), Algorithms)
	if err != nil || len(jws.Signatures) != 1 {
		return nil, false
	}
	h := jws.Signatures[0].Header
	if typ, _ := h.ExtraHeaders[jose.HeaderType].(string); typ != "dbsc+jwt" {
		return nil, false
	}
	with := key
	if key == nil {
		if h.JSONWebKey == nil || !h.JSONWebKey.IsPublic() || !h.JSONWebKey.Valid() {
			return nil, false
		}
		with = h.JSONWebKey
	} else if h.JSONWebKey != nil {
		return nil, false // a refresh carries no key
	}
	payload, err := jws.Verify(with)
	if err != nil {
		return nil, false
	}
	var c struct {
		Jti string `json:"jti"`
	}
	if json.Unmarshal(payload, &c) != nil {
		return nil, false
	}
	return &Proof{Key: with, Jti: c.Jti}, true
}

// SFString is a structured-field string's value ("x" is x), or "".
func SFString(v string) string {
	v = strings.TrimSpace(v)
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return ""
	}
	v = v[1 : len(v)-1]
	if strings.ContainsAny(v, `"\`) {
		return ""
	}
	return v
}

// SessionID is a refresh's Sec-Secure-Session-Id: the draft's structured
// string ("id"), or the bare identifier Chromium sends (trial of
// 2026-12-29, Chrome 159: it writes the identifier as it was given, with
// no quotes). A bare one must be a token Hagane could have issued.
func SessionID(v string) string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, `"`) {
		return SFString(v)
	}
	if v == "" || strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
		return ""
	}
	return v
}

// Instructions are the session instructions a registration and a refresh
// answer with: the bound cookie, for the whole origin.
func Instructions(id string) map[string]any {
	return map[string]any{
		"session_identifier": id,
		"refresh_url":        RefreshPath,
		"scope":              map[string]any{"include_site": false},
		"credentials": []map[string]any{{"type": "cookie", "name": Cookie,
			"attributes": "Secure; HttpOnly; SameSite=Lax; Path=/"}},
	}
}
