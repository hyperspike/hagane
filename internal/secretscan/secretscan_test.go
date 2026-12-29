package secretscan

import (
	"crypto/sha256"
	"strings"
	"testing"
)

// The tokens are built here, so this file holds none.
func rep(s string, n int) string { return strings.Repeat(s, n)[:n] }

func TestScan(t *testing.T) {
	for _, tok := range []string{
		"hguser_" + rep("aB3-", 43),
		"hgbot_" + rep("x_Z9", 43),
		"hgagent_" + rep("Q", 43),
		"hgscim_" + rep("ab", 43),
		"hgssf_" + rep("Zz-_", 43),
		"hgj_" + rep("0af9", 64),
		"hgr_" + rep("12cd", 64),
	} {
		got := Scan([]byte("a = 1\nTOKEN=\"" + tok + "\"\n"))
		if len(got) != 1 || got[0].Hash != sha256.Sum256([]byte(tok)) || got[0].Line != 2 {
			t.Errorf("%s: %+v", tok[:8], got)
		}
	}
	for name, text := range map[string]string{
		"too short":     "hguser_" + rep("a", 42),
		"too long":      "hguser_" + rep("a", 44),
		"inside a word": "xhguser_" + rep("a", 43),
		"not hex":       "hgj_" + rep("g", 64),
		"another kind":  "hgfoo_" + rep("a", 43),
		"ssf too short": "hgssf_" + rep("a", 42),
		"binary":        "\x00hguser_" + rep("a", 43),
	} {
		if got := Scan([]byte(text)); len(got) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	tok := "hguser_" + rep("aB3-", 43)
	if got := Scan([]byte(tok + "\n" + tok + "\n")); len(got) != 1 {
		t.Errorf("one token twice: %+v", got)
	}
	if r := Redact(tok); r != "hguser_…aB3-"[:len("hguser_…")]+tok[len(tok)-4:] {
		t.Errorf("redact: %q", r)
	}
}
