// Package secretscan finds Hagane's own tokens in what people push. Every
// other credential is gitdb's to find: it scans each push with Gitleaks'
// rules and its own (gitdb's design §11.9). Hagane's tokens are prefixed
// ("hguser_", "hgbot_", "hgagent_", "hgscim_" and Shared Signals
// receivers' "hgssf_" with 43 base64url characters, 256 random bits;
// Actions' "hgj_" and "hgr_" with 64 hex digits), so a match is almost
// always one, and the policy hook can tell a live one by its hash. None
// has a checksum, nor needs one: the prefix, the exact length and the
// word boundaries keep chance matches rare, and one that isn't a live
// token's hash costs a lookup and is let through.
package secretscan

import (
	"bytes"
	"crypto/sha256"
	"regexp"
)

var token = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(hg(?:user|bot|agent|scim|ssf)_[A-Za-z0-9_-]{43}|hg[jr]_[0-9a-f]{64})(?:[^A-Za-z0-9_-]|$)`)

// Finding is a Hagane token in a file.
type Finding struct {
	// Hash is the token's SHA-256, as Hagane stores it.
	Hash [32]byte
	// Redacted is its prefix and last four characters.
	Redacted string
	// Line is the 1-based line it is on.
	Line int
}

// MaxScan is the most of a file Scan reads, as gitdb's
// secret_scan_max_blob.
const MaxScan = 1 << 20

// Binary reports whether data looks like a binary file, as git decides:
// a NUL in its first 8000 bytes.
func Binary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0
}

// Scan finds the Hagane tokens in a text file's first MaxScan bytes, each
// distinct token once, in order. A binary file has none.
func Scan(data []byte) []Finding {
	if len(data) > MaxScan {
		data = data[:MaxScan]
	}
	if Binary(data) {
		return nil
	}
	var out []Finding
	seen := map[[32]byte]bool{}
	for _, m := range token.FindAllSubmatchIndex(data, -1) {
		s, e := m[2], m[3]
		h := sha256.Sum256(data[s:e])
		if seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, Finding{Hash: h, Redacted: Redact(string(data[s:e])), Line: 1 + bytes.Count(data[:s], []byte("\n"))})
	}
	return out
}

// Redact keeps a token's prefix, through its underscore, and its last
// four characters.
func Redact(tok string) string {
	i := bytes.IndexByte([]byte(tok), '_')
	if i < 0 || len(tok) < i+9 {
		return "…"
	}
	return tok[:i+1] + "…" + tok[len(tok)-4:]
}
