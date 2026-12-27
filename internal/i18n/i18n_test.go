package i18n

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestFormat(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		m    string
		args Args
		want string
	}{
		{"Hello {who}.", Args{"who": "bob"}, "Hello bob."},
		{"{count} request | {count} requests", Args{"count": 1}, "1 request"},
		{"{count} request | {count} requests", Args{"count": 3}, "3 requests"},
		{"none | one | {count} many", Args{"count": 0}, "none"},
		{"none | one | {count} many", Args{"count": 7}, "7 many"},
		{"{missing} stays", nil, "{missing} stays"},
		{"an open { brace", Args{"x": 1}, "an open { brace"},
	} {
		if got := Format(c.m, c.args); got != c.want {
			t.Errorf("Format(%q) = %q, want %q", c.m, got, c.want)
		}
	}
	if got := T(Default, "no.such.key", nil); got != "no.such.key" {
		t.Errorf("a missing key: %q", got)
	}
}

func TestPseudo(t *testing.T) {
	t.Parallel()
	got := T(Pseudo, "app.approvals.waiting", Args{"count": 2})
	if !strings.HasPrefix(got, "⟦2 ") || !strings.HasSuffix(got, "⟧") || strings.Contains(got, "agent") || strings.Contains(got, "{") {
		t.Errorf("pseudo: %q", got)
	}
	if n, en := len([]rune(got)), len(T(Default, "app.approvals.waiting", Args{"count": 2})); n < en*13/10 {
		t.Errorf("pseudo isn't longer: %d runes against %d", n, en)
	}
}

// TestKeysUsed: every key in the catalogue is used somewhere, by the SPA
// or by Go, and every key the Go code names is in the catalogue (the SPA's
// are checked by vue-tsc, through its MessageKey type).
func TestKeysUsed(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	goKey := regexp.MustCompile(`i18n\.T\([^,]+,\s*"([^"]+)"`)
	var sources strings.Builder
	for _, dir := range []string{filepath.Join(root, "internal"), filepath.Join(root, "web", "src")} {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == "testdata" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			ext := filepath.Ext(p)
			if ext != ".go" && ext != ".ts" && ext != ".vue" || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			b, err := os.ReadFile(p) //nolint:gosec // G304: the repository's own sources
			if err != nil {
				return err
			}
			if ext == ".go" {
				for _, m := range goKey.FindAllSubmatch(b, -1) {
					if k := string(m[1]); !strings.HasSuffix(k, ".") && !Has(k) {
						t.Errorf("%s names %q, which isn't in the catalogue", p, m[1])
					}
				}
			}
			sources.Write(b)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	all := sources.String()
	for _, k := range Keys() {
		// A key may be built from a prefix ("email.did." + reason): its
		// prefix counts.
		used := strings.Contains(all, `"`+k+`"`) || strings.Contains(all, "'"+k+"'")
		for p := k; !used && strings.Contains(p, "."); {
			p = p[:strings.LastIndexByte(p, '.')]
			used = strings.Contains(all, `"`+p+`."`) || strings.Contains(all, "`"+p+".") || strings.Contains(all, "'"+p+".")
		}
		if !used {
			t.Errorf("%s isn't used", k)
		}
	}
}
