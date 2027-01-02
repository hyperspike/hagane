package localpw

import (
	"bufio"
	"context"
	"crypto/sha1" // #nosec G505 -- Pwned Passwords' range API is keyed by SHA-1; nothing is kept with it
	_ "embed"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/metrics"
)

// breachedList is the top 100,000 breached passwords (the UK NCSC's, from
// Have I Been Pwned, by way of SecLists: breached.LICENSE), only those
// of MinLength characters or more, NFC and lowercased: a shorter one is
// refused for its length already.
//
//go:embed breached.txt
var breachedList string

var bundled = sync.OnceValue(func() map[string]struct{} {
	m := make(map[string]struct{}, 2048)
	for l := range strings.SplitSeq(breachedList, "\n") {
		if l != "" {
			m[l] = struct{}{}
		}
	}
	return m
})

// InBundled says whether pw (normalised) is in the bundled list, whatever
// its case.
func InBundled(pw string) bool {
	_, ok := bundled()[strings.ToLower(pw)]
	return ok
}

// PwnedTimeout is how long the range API has to answer before the bundled
// list decides alone.
const PwnedTimeout = 2 * time.Second

// Breach checks new passwords against the bundled list and, when URL is
// set (HAGANE_PWNED_PASSWORDS_URL), a Pwned Passwords range API: Have I
// Been Pwned's (https://api.pwnedpasswords.com) or a mirror of it. Only
// the first 5 hex digits of the password's SHA-1 are sent (k-anonymity),
// with Add-Padding, so the answer's size says nothing either. The zero
// value checks the bundled list only.
type Breach struct {
	URL    string
	Client *http.Client
}

// Breached says whether pw (normalised) is a breached password. The range
// API failing or not answering in PwnedTimeout leaves the bundled list to
// decide; the miss is logged and counted.
func (b Breach) Breached(ctx context.Context, pw string) bool {
	if InBundled(pw) {
		return true
	}
	if b.URL == "" {
		return false
	}
	found, err := b.pwned(ctx, pw)
	if err != nil {
		slog.Warn("passwords: the Pwned Passwords range API didn't answer; the bundled list decided alone", "err", err)
		metrics.PwnedLookup("failed")
		return false
	}
	if found {
		metrics.PwnedLookup("breached")
	} else {
		metrics.PwnedLookup("clean")
	}
	return found
}

func (b Breach) pwned(ctx context.Context, pw string) (bool, error) {
	digest := sha1Hex(pw)
	prefix, suffix := digest[:5], digest[5:]
	ctx, cancel := context.WithTimeout(ctx, PwnedTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(b.URL, "/")+"/range/"+prefix, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Add-Padding", "true")
	req.Header.Set("User-Agent", "Hagane")
	c := b.Client
	if c == nil {
		c = http.DefaultClient
	}
	res, err := c.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return false, fmt.Errorf("range API answered %s", res.Status)
	}
	sc := bufio.NewScanner(io.LimitReader(res.Body, 4<<20))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		s, count, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		// Padding is suffixes with a count of 0.
		if strings.EqualFold(s, suffix) && strings.TrimSpace(count) != "0" {
			return true, nil
		}
	}
	if err := sc.Err(); err != nil {
		return false, err
	}
	return false, nil
}

// Check is whether pw (normalised) may be login's new password: the rules
// (Rules), none of history (the account's last hashes), and not
// breached. Its error is a *Refusal.
func (b Breach) Check(ctx context.Context, pw, login string, history []string) error {
	if err := Rules(pw, login); err != nil {
		return err
	}
	if InHistory(pw, history) {
		return ErrReused
	}
	if b.Breached(ctx, pw) {
		return ErrBreached
	}
	return nil
}

// sha1Hex is the range API's key for pw: its SHA-1, in upper-case hex.
func sha1Hex(pw string) string {
	sum := sha1.Sum([]byte(pw)) // #nosec G401 -- Pwned Passwords' range API is keyed by SHA-1; nothing is kept with it
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}
