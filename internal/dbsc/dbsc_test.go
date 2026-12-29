package dbsc

import (
	"testing"
	"time"
)

func TestChallenge(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_800_000_000, 0)
	c := Challenge("secret", at)
	if !ChallengeOK("secret", c, at) || !ChallengeOK("secret", c, at.Add(bucket)) {
		t.Fatal("a challenge isn't good for its bucket and the next")
	}
	if ChallengeOK("secret", c, at.Add(2*bucket)) || ChallengeOK("other", c, at) || ChallengeOK("secret", "", at) {
		t.Fatal("a challenge is good too long, or for another session")
	}
	if r := Registration("secret", at); r != `(ES256 RS256);path="/login/dbsc/start";challenge="`+c+`"` {
		t.Errorf("registration %s", r)
	}
}

func TestSFString(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{`"abc"`: "abc", ` "a-b" `: "a-b", `abc`: "", `"a"b"`: "", `"`: "", `"a\"`: ""} {
		if got := SFString(in); got != want {
			t.Errorf("SFString(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSessionID(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{`"abc"`: "abc", `abc`: "abc", ` EFa-M_9 `: "EFa-M_9", `"a"b"`: "", `a b`: "", `a;b`: "", ``: "", `""`: ""} {
		if got := SessionID(in); got != want {
			t.Errorf("SessionID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestVerifyRefusesNone(t *testing.T) {
	t.Parallel()
	if _, ok := Verify("eyJhbGciOiJub25lIiwidHlwIjoiZGJzYytqd3QifQ.eyJqdGkiOiJ4In0.", nil); ok {
		t.Fatal("an unsigned proof verified")
	}
}
