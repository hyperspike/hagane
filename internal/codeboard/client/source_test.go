package client

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSourceOptions(t *testing.T) {
	root := t.TempDir()
	if o := LoadSourceOptions(root); o.Disabled || o.ignored("a/b.go") {
		t.Fatalf("defaults: %+v", o)
	}
	if err := os.MkdirAll(filepath.Join(root, ".codeboard"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".codeboard", "source-ignore"), []byte("# secrets\nsecrets/\n*.pem\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := LoadSourceOptions(root)
	for path, want := range map[string]bool{"secrets/a.go": true, "deploy/tls.pem": true, "cmd/main.go": false} {
		if o.ignored(path) != want {
			t.Errorf("%s ignored: %v", path, !want)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".codeboard", "config"), []byte("source = off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !LoadSourceOptions(root).Disabled {
		t.Error("config source = off ignored")
	}
	t.Setenv("CODEBOARD_CLIENT_SOURCE", "OFF")
	if !LoadSourceOptions(t.TempDir()).Disabled {
		t.Error("CODEBOARD_CLIENT_SOURCE=OFF ignored")
	}
}
