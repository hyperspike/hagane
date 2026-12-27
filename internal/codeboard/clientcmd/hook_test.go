package clientcmd

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallHooksUser(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	if err := clientInstallHooksCmd([]string{"--user", "--strict", "--command", "codeboard"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(cfg, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "codeboard client hook-guard --strict") {
		t.Errorf("user settings:\n%s", b)
	}
	for _, args := range [][]string{{"--user", "--shared"}, {"--user", "."}} {
		if err := clientInstallHooksCmd(args, io.Discard); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
}
