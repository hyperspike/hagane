package localpw

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" // #nosec G505 -- RFC 6238 TOTP's HMAC-SHA1, which every authenticator app speaks
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/boombuler/barcode/qr"
)

// TOTP is RFC 6238's, as authenticator apps speak it: HMAC-SHA-1, 6
// digits, 30-second steps; a code is taken a step early or late too.
const (
	totpStep   = 30
	totpDigits = 6
	totpSkew   = 1
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret is a TOTP secret, 160 random bits in base32 (RFC 4226's
// recommended length), as an authenticator app is given it.
func NewSecret() string {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	return b32.EncodeToString(b)
}

// URI is the otpauth:// URI an authenticator app scans: the secret for
// account at issuer.
func URI(issuer, account, secret string) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	v := url.Values{"secret": {secret}, "issuer": {issuer}, "algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"}}
	return "otpauth://totp/" + label + "?" + v.Encode()
}

// Step is the TOTP step at t.
func Step(t time.Time) int64 { return t.Unix() / totpStep }

// Code is secret's code for step.
func Code(secret string, step int64) (string, error) {
	key, err := b32.DecodeString(strings.ToUpper(secret))
	if err != nil {
		return "", err
	}
	m := hmac.New(sha1.New, key)
	_ = binary.Write(m, binary.BigEndian, uint64(step)) // #nosec G115 -- a step is a count of 30 seconds since 1970, never negative
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", totpDigits, v%1_000_000), nil
}

// IsCode says whether s looks like a TOTP code (6 digits, spaces aside),
// not a recovery code.
func IsCode(s string) bool {
	s = strings.ReplaceAll(strings.TrimSpace(s), " ", "")
	if len(s) != totpDigits {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// VerifyCode checks code against secret at now, a step either side
// allowed, and only steps after last (the last one used): each step is
// used once. It answers the step the code is for.
func VerifyCode(secret, code string, now time.Time, last int64) (int64, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if !IsCode(code) {
		return 0, false
	}
	at := Step(now)
	for d := int64(-totpSkew); d <= totpSkew; d++ {
		step := at + d
		if step <= last {
			continue
		}
		want, err := Code(secret, step)
		if err != nil {
			return 0, false
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// QR is uri as a QR code's modules, a row a string of '1' (dark) and
// '0', for the page to draw without an image.
func QR(uri string) ([]string, error) {
	c, err := qr.Encode(uri, qr.M, qr.Auto)
	if err != nil {
		return nil, err
	}
	b := c.Bounds()
	rows := make([]string, 0, b.Dy())
	for y := b.Min.Y; y < b.Max.Y; y++ {
		var sb strings.Builder
		for x := b.Min.X; x < b.Max.X; x++ {
			if r, _, _, _ := c.At(x, y).RGBA(); r == 0 {
				sb.WriteByte('1')
			} else {
				sb.WriteByte('0')
			}
		}
		rows = append(rows, sb.String())
	}
	return rows, nil
}
