// Package localpw is local accounts' passwords with TOTP
// (docs/design/local-accounts.md §2): the password's rules and its
// argon2id hash, the breached-password check, TOTP (RFC 6238) and
// recovery codes. It keeps nothing itself: internal/login and
// internal/server store what it makes through 00629's functions.
package localpw

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/text/unicode/norm"
)

// MinLength and MaxLength bound a password, in characters after NFC.
const (
	MinLength = 12
	MaxLength = 256
	// History is how many of an account's passwords, the current one
	// among them, a new one may not be.
	History = 5
)

// Params are argon2id's: memory in KiB, passes, and lanes.
type Params struct {
	Memory  uint32
	Time    uint32
	Threads uint8
}

// Default is what a password is hashed with (m=64 MiB, t=3, p=2). A hash
// made with others is rehashed at the next sign-in.
var Default = Params{Memory: 64 * 1024, Time: 3, Threads: 2}

func (p Params) orDefault() Params {
	if p.Memory == 0 || p.Time == 0 || p.Threads == 0 {
		return Default
	}
	return p
}

const (
	saltLen = 16
	keyLen  = 32
)

// Normalise is the password as it is checked and hashed: NFC, so that the
// same characters typed on two keyboards are one password.
func Normalise(pw string) string { return norm.NFC.String(pw) }

// Refusal is why a new password isn't taken; its text is for the person.
type Refusal struct{ Reason, Msg string }

func (r *Refusal) Error() string { return r.Msg }

// Refusals.
var (
	ErrLength   = &Refusal{"length", fmt.Sprintf("A password is %d to %d characters.", MinLength, MaxLength)}
	ErrLogin    = &Refusal{"login", "A password can't be your login."}
	ErrBreached = &Refusal{"breached", "That password is in lists of breached passwords, which attackers try first. Choose another."}
	ErrReused   = &Refusal{"reused", fmt.Sprintf("That is one of your last %d passwords. Choose another.", History)}
	ErrInvalid  = &Refusal{"invalid", "A password can't hold control characters or invalid text."}
)

// Rules checks a new password (normalised) against the rules that need
// nothing else: its length, and not being the login. Breached lists and
// the account's history are the caller's.
func Rules(pw, login string) error {
	if !utf8.ValidString(pw) || strings.ContainsFunc(pw, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return ErrInvalid
	}
	if n := utf8.RuneCountInString(pw); n < MinLength || n > MaxLength {
		return ErrLength
	}
	if strings.EqualFold(pw, login) {
		return ErrLogin
	}
	return nil
}

// Hash is pw's argon2id hash, in the PHC string format, which carries its
// parameters and salt: $argon2id$v=19$m=65536,t=3,p=2$<salt>$<key>.
func Hash(pw string, p Params) string {
	p = p.orDefault()
	salt := make([]byte, saltLen)
	_, _ = rand.Read(salt)
	key := argon2.IDKey([]byte(pw), salt, p.Time, p.Memory, p.Threads, keyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, p.Memory, p.Time, p.Threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}

var errHash = errors.New("localpw: not an argon2id hash")

func parse(encoded string) (Params, []byte, []byte, error) {
	var p Params
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return p, nil, nil, errHash
	}
	var v int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &v); err != nil || v != argon2.Version {
		return p, nil, nil, errHash
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.Memory, &p.Time, &p.Threads); err != nil ||
		p.Memory == 0 || p.Time == 0 || p.Threads == 0 || p.Memory > 4<<20 || p.Time > 64 {
		return p, nil, nil, errHash
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return p, nil, nil, errHash
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(key) == 0 {
		return p, nil, nil, errHash
	}
	return p, salt, key, nil
}

// Verify says whether pw is encoded's password, and whether encoded
// should be made again with p (its parameters aren't p's).
func Verify(pw, encoded string, p Params) (ok, rehash bool) {
	hp, salt, key, err := parse(encoded)
	if err != nil {
		return false, false
	}
	got := argon2.IDKey([]byte(pw), salt, hp.Time, hp.Memory, hp.Threads, uint32(len(key))) // #nosec G115 -- key is a stored Argon2id hash, tens of bytes
	if subtle.ConstantTimeCompare(got, key) != 1 {
		return false, false
	}
	return true, hp != p.orDefault()
}

// dummy is a hash to verify against when there is no account, so that a
// sign-in for a login that doesn't exist takes as long as one that does.
// It is made at its first use.
var dummy sync.Map // Params → hash

// Waste spends a verification's time and memory on nothing.
func Waste(pw string, p Params) {
	p = p.orDefault()
	h, ok := dummy.Load(p)
	if !ok {
		h, _ = dummy.LoadOrStore(p, Hash("not anyone's password", p))
	}
	Verify(pw, h.(string), p)
}

// InHistory says whether pw is any of hashes.
func InHistory(pw string, hashes []string) bool {
	for _, h := range hashes {
		if ok, _ := Verify(pw, h, Default); ok {
			return true
		}
	}
	return false
}

// WithHistory is hashes with h first, keeping the last History.
func WithHistory(h string, hashes []string) []string {
	out := append([]string{h}, hashes...)
	if len(out) > History {
		out = out[:History]
	}
	return out
}
