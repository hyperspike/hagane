package localpw

import (
	"crypto/rand"
	"crypto/sha256"
	"strings"
)

// RecoveryCodes is how many recovery codes an account is given.
const RecoveryCodes = 10

// recoveryAlphabet is lowercase letters and digits that can't be misread
// as one another (no 0/o, 1/l/i).
const recoveryAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// NewRecoveryCodes is RecoveryCodes fresh codes, each 12 characters in
// three groups (xxxx-xxxx-xxxx, about 59 bits), and their hashes, what is
// kept.
func NewRecoveryCodes() (codes []string, hashes [][]byte) {
	for range RecoveryCodes {
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		var sb strings.Builder
		for i, x := range b {
			if i > 0 && i%4 == 0 {
				sb.WriteByte('-')
			}
			// 31 symbols: 256 % 31 leaves a bias of under 1%, which
			// costs a fraction of a bit of the code's 59.
			sb.WriteByte(recoveryAlphabet[int(x)%len(recoveryAlphabet)])
		}
		c := sb.String()
		codes, hashes = append(codes, c), append(hashes, HashRecovery(c))
	}
	return codes, hashes
}

// HashRecovery is how a recovery code is kept and looked up: SHA-256 of
// it without its dashes or spaces, lowercased. The codes are random, so a
// slow hash would add nothing a guesser could feel.
func HashRecovery(code string) []byte {
	c := strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
	h := sha256.Sum256([]byte("hagane-recovery:" + c))
	return h[:]
}
