package client

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGoModCache(t *testing.T) {
	dir := t.TempDir()
	mod := filepath.Join(dir, "gopath", "pkg", "mod")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(dir, "goenv")
	if err := os.WriteFile(envFile, []byte("GOMODCACHE="+dir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := func(m map[string]string) Getenv { return func(k string) string { return m[k] } }
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"GOMODCACHE":    {map[string]string{"GOMODCACHE": mod, "GOENV": "off"}, mod},
		"GOPATH":        {map[string]string{"GOPATH": filepath.Join(dir, "gopath") + string(filepath.ListSeparator) + "/x", "GOENV": "off"}, mod},
		"go env file":   {map[string]string{"GOENV": envFile}, dir},
		"missing":       {map[string]string{"GOMODCACHE": filepath.Join(dir, "nope"), "GOENV": "off"}, ""},
		"relative":      {map[string]string{"GOMODCACHE": "rel", "GOENV": "off"}, ""},
		"vetoed":        {map[string]string{"GOMODCACHE": mod, "GOENV": "off", "CODEBOARD_CLIENT_ANALYZE_DEPS": "off"}, ""},
		"env overrides": {map[string]string{"GOMODCACHE": mod, "GOENV": envFile}, mod},
	} {
		if got := GoModCache(env(tc.env)); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
