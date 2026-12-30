package licence

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func testKey(t *testing.T) (Keyring, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return Keyring{"test-1": pub}, priv
}

func day(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

func payload() Payload {
	return Payload{ID: uuid.New(), Customer: "Acme", Issued: day("2027-01-01"), Starts: day("2027-01-01"),
		Expires: day("2028-01-01"), Seats: 50}
}

func TestParse(t *testing.T) {
	t.Parallel()
	keys, priv := testKey(t)
	file, err := Sign(payload(), "test-1", priv)
	if err != nil {
		t.Fatal(err)
	}
	l, err := Parse([]byte(file), keys)
	if err != nil || l.Customer != "Acme" || l.Seats != 50 || l.Raw != file {
		t.Fatalf("%+v %v", l, err)
	}
	// Mail reflows it, indents it, or adds CRLFs: it still reads.
	mangled := "\r\n  " + strings.ReplaceAll(file, "\n", "\r\n   ")
	if _, err := Parse([]byte(mangled), keys); err != nil {
		t.Fatalf("mangled: %v", err)
	}
	// This build's keys don't know the test key.
	if _, err := Parse([]byte(file), Keys); !errors.Is(err, ErrKey) {
		t.Fatalf("real keys: %v", err)
	}
	// Any change to the payload breaks the signature.
	lines := strings.Split(file, "\n")
	b := []byte(lines[1])
	b[10] ^= 1
	lines[1] = string(b)
	if _, err := Parse([]byte(strings.Join(lines, "\n")), keys); err == nil {
		t.Fatal("a changed payload verified")
	}
	// Signed by another key of the same id.
	_, other := testKey(t)
	forged, _ := Sign(payload(), "test-1", other)
	if _, err := Parse([]byte(forged), keys); !errors.Is(err, ErrSignature) {
		t.Fatalf("forged: %v", err)
	}
	for _, bad := range []string{"", "hello", "-----BEGIN HAGANE LICENCE-----\nabc\n-----END HAGANE LICENCE-----"} {
		if _, err := Parse([]byte(bad), keys); !errors.Is(err, ErrFormat) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	p := payload()
	p.Seats = 0
	if _, err := Sign(p, "test-1", priv); err == nil {
		t.Fatal("signed a licence of no seats")
	}
	p = payload()
	p.Expires = p.Starts
	if _, err := Sign(p, "test-1", priv); err == nil {
		t.Fatal("signed a licence that ends as it starts")
	}
}

func TestJudge(t *testing.T) {
	t.Parallel()
	keys, priv := testKey(t)
	file, _ := Sign(payload(), "test-1", priv)
	l, err := Parse([]byte(file), keys)
	if err != nil {
		t.Fatal(err)
	}
	trial := day("2026-12-01")
	var zero time.Time
	for _, c := range []struct {
		name     string
		l        *Licence
		seen     time.Time
		now      string
		want     State
		readOnly bool
		seats    int
	}{
		{"trial", nil, zero, "2026-12-20", StateTrial, false, 0},
		{"trial over", nil, zero, "2026-12-31", StateExpired, true, 0},
		{"not started is the trial", l, zero, "2026-12-20", StateTrial, false, 0},
		{"not started past the trial", l, zero, "2026-12-31", StateExpired, true, 0},
		{"valid", l, zero, "2027-06-01", StateValid, false, 50},
		{"expiring", l, zero, "2027-12-15", StateExpiring, false, 50},
		{"grace", l, zero, "2028-01-15", StateGrace, false, 50},
		{"expired", l, zero, "2028-02-01", StateExpired, true, 50},
		{"a clock turned back", l, day("2028-02-01"), "2027-06-01", StateExpired, true, 50},
	} {
		s := Judge(c.l, trial, c.seen, day(c.now))
		if s.State != c.want || s.ReadOnly != c.readOnly || s.Seats != c.seats || (c.want != StateValid && s.Reason == "") {
			t.Errorf("%s: %+v", c.name, s)
		}
	}	// Not enforced, every one of them is off: nothing limited, nothing said.
	for _, l := range []*Licence{nil, l} {
		for _, now := range []string{"2026-12-20", "2028-02-01"} {
			if s := JudgeAt(false, l, trial, zero, day(now)); s.State != StateOff || s.ReadOnly || s.Seats != 0 || s.Reason != "" || s.Licence != l {
				t.Errorf("not enforced, %s: %+v", now, s)
			}
		}
	}
}
