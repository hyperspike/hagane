package localpw

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var cheap = Params{Memory: 1024, Time: 1, Threads: 1}

func TestHash(t *testing.T) {
	t.Parallel()
	h := Hash("correct horse battery staple", cheap)
	if !strings.HasPrefix(h, "$argon2id$v=19$m=1024,t=1,p=1$") {
		t.Fatalf("hash %s", h)
	}
	if h2 := Hash("correct horse battery staple", cheap); h2 == h {
		t.Errorf("two hashes of one password are the same: no salt")
	}
	if ok, rehash := Verify("correct horse battery staple", h, cheap); !ok || rehash {
		t.Errorf("verify: %v %v", ok, rehash)
	}
	if ok, _ := Verify("correct horse battery stapler", h, cheap); ok {
		t.Errorf("another password verified")
	}
	// Other parameters than today's: it should be made again.
	if ok, rehash := Verify("correct horse battery staple", h, Params{Memory: 2048, Time: 1, Threads: 1}); !ok || !rehash {
		t.Errorf("verify with new parameters: %v %v", ok, rehash)
	}
	for _, bad := range []string{"", "$2a$10$x", "$argon2id$v=19$m=1024,t=1,p=1$!!$!!", "$argon2i$v=19$m=1024,t=1,p=1$AAAA$AAAA"} {
		if ok, _ := Verify("x", bad, cheap); ok {
			t.Errorf("%q verified", bad)
		}
	}
	// The default is the design's: m=64 MiB, t=3, p=2.
	if Default != (Params{Memory: 65536, Time: 3, Threads: 2}) {
		t.Errorf("default parameters %+v", Default)
	}
}

func TestRules(t *testing.T) {
	t.Parallel()
	for pw, want := range map[string]error{
		"short":                     ErrLength,
		strings.Repeat("a", 11):     ErrLength,
		strings.Repeat("a", 12):     nil,
		strings.Repeat("é", 256):    nil, // characters, not bytes
		strings.Repeat("a", 257):    ErrLength,
		"Bea.Longname1":             ErrLogin,
		"with a\nnewline in it":     ErrInvalid,
		"any characters at all ✓ 🔑": nil,
	} {
		if got := Rules(pw, "bea.longname1"); !errors.Is(got, want) {
			t.Errorf("Rules(%q): %v, want %v", pw, got, want)
		}
	}
	// NFC: a decomposed é is the composed one.
	if Normalise("cafe\u0301") != "caf\u00e9" {
		t.Errorf("not NFC")
	}
}

func TestHistory(t *testing.T) {
	t.Parallel()
	var hist []string
	for i := range 7 {
		hist = WithHistory(Hash(strings.Repeat(string(rune('a'+i)), 12), cheap), hist)
	}
	if len(hist) != History {
		t.Fatalf("history of %d", len(hist))
	}
	// The last 5 are refused; older ones not.
	if !InHistory(strings.Repeat("g", 12), hist) || !InHistory(strings.Repeat("c", 12), hist) {
		t.Errorf("a recent password isn't in the history")
	}
	if InHistory(strings.Repeat("b", 12), hist) {
		t.Errorf("the sixth-last password is in the history")
	}
}

func TestBundled(t *testing.T) {
	t.Parallel()
	if n := len(bundled()); n < 1000 {
		t.Errorf("the bundled list has %d passwords", n)
	}
	for _, pw := range []string{"q1w2e3r4t5y6", "Q1W2E3R4T5Y6", "qwerty123456"} {
		if !InBundled(pw) {
			t.Errorf("%q isn't breached", pw)
		}
	}
	if InBundled("correct horse battery staple, mine") {
		t.Errorf("a new password is breached")
	}
	for pw := range bundled() {
		if len([]rune(pw)) < MinLength || pw != strings.ToLower(pw) || pw != Normalise(pw) {
			t.Errorf("the bundled list has %q", pw)
		}
	}
}

func TestPwned(t *testing.T) {
	t.Parallel()
	pw := "correct horse battery staple, mine"
	var gotPath, gotPadding string
	breached := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotPadding = r.URL.Path, r.Header.Get("Add-Padding")
		suffix := "" // the password's, to say it's breached
		if breached {
			suffix = pwnedSuffix(pw)
		}
		_, _ = w.Write([]byte("0000000000000000000000000000000000A:0\r\n"))
		if suffix != "" {
			_, _ = w.Write([]byte(suffix + ":42\r\n"))
		}
		// Padding names the suffix with a count of 0: not breached.
		_, _ = w.Write([]byte("FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF:0\r\n"))
	}))
	defer srv.Close()
	b := Breach{URL: srv.URL + "/", Client: srv.Client()}
	if !b.Breached(context.Background(), pw) {
		t.Errorf("a breached password the API names")
	}
	if len(gotPath) != len("/range/")+5 || !strings.HasPrefix(gotPath, "/range/") || gotPadding != "true" {
		t.Errorf("the request: %s, Add-Padding %q", gotPath, gotPadding)
	}
	if strings.Contains(gotPath, pwnedSuffix(pw)) {
		t.Errorf("more than the prefix left")
	}
	breached = false
	if b.Breached(context.Background(), pw) {
		t.Errorf("a password the API doesn't name")
	}
	// The API down: the bundled list decides alone.
	down := Breach{URL: "http://127.0.0.1:0", Client: &http.Client{Transport: failing{}}}
	if down.Breached(context.Background(), pw) {
		t.Errorf("a password with the API down")
	}
	if !down.Breached(context.Background(), "q1w2e3r4t5y6") {
		t.Errorf("a bundled password with the API down")
	}
	// None set: no call.
	if (Breach{}).Breached(context.Background(), pw) {
		t.Errorf("a password with no API")
	}
	if err := (Breach{}).Check(context.Background(), "q1w2e3r4t5y6", "bea", nil); !errors.Is(err, ErrBreached) {
		t.Errorf("Check of a breached password: %v", err)
	}
}

type failing struct{}

func (failing) RoundTrip(*http.Request) (*http.Response, error) { return nil, errors.New("no network") }

func pwnedSuffix(pw string) string { return sha1Hex(pw)[5:] }

func TestTOTP(t *testing.T) {
	t.Parallel()
	// RFC 6238's SHA-1 vectors, to 6 digits: the secret is
	// "12345678901234567890".
	secret := b32.EncodeToString([]byte("12345678901234567890"))
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 2000000000: "279037"} {
		got, err := Code(secret, Step(time.Unix(at, 0)))
		if err != nil || got != want {
			t.Errorf("at %d: %s (%v), want %s", at, got, err, want)
		}
	}
	now := time.Unix(1234567890, 0)
	code, _ := Code(secret, Step(now))
	step, ok := VerifyCode(secret, code, now, 0)
	if !ok || step != Step(now) {
		t.Fatalf("verify: %d %v", step, ok)
	}
	// Once: not again at its step.
	if _, ok := VerifyCode(secret, code, now, step); ok {
		t.Errorf("a code used again")
	}
	// A step either side, not two.
	prev, _ := Code(secret, Step(now)-1)
	if s, ok := VerifyCode(secret, prev, now, 0); !ok || s != Step(now)-1 {
		t.Errorf("a step early: %d %v", s, ok)
	}
	old, _ := Code(secret, Step(now)-2)
	if _, ok := VerifyCode(secret, old, now, 0); ok {
		t.Errorf("two steps early")
	}
	if _, ok := VerifyCode(secret, "abcdef", now, 0); ok || IsCode("12345") || !IsCode("123 456") {
		t.Errorf("codes that aren't")
	}
	s := NewSecret()
	if len(s) != 32 || s == NewSecret() {
		t.Errorf("secret %q", s)
	}
	uri := URI("Hagane (hagane.test)", "bea", s)
	if !strings.HasPrefix(uri, "otpauth://totp/Hagane%20%28hagane.test%29:bea?") || !strings.Contains(uri, "secret="+s) {
		t.Errorf("uri %s", uri)
	}
	rows, err := QR(uri)
	if err != nil || len(rows) < 21 || len(rows[0]) != len(rows) || strings.Trim(rows[0], "01") != "" {
		t.Errorf("qr %d rows (%v)", len(rows), err)
	}
}

func TestRecoveryCodes(t *testing.T) {
	t.Parallel()
	codes, hashes := NewRecoveryCodes()
	if len(codes) != RecoveryCodes || len(hashes) != RecoveryCodes {
		t.Fatalf("%d codes, %d hashes", len(codes), len(hashes))
	}
	seen := map[string]bool{}
	for i, c := range codes {
		if len(c) != 14 || c[4] != '-' || c[9] != '-' || seen[c] {
			t.Errorf("code %q", c)
		}
		seen[c] = true
		// Typed with spaces, in capitals, without dashes: the same.
		typed := strings.ToUpper(strings.ReplaceAll(c, "-", " "))
		if string(HashRecovery(typed)) != string(hashes[i]) {
			t.Errorf("%q doesn't hash as %q", typed, c)
		}
	}
}
