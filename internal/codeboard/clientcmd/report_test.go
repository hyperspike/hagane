package clientcmd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReportTarget(t *testing.T) {
	repo := t.TempDir()
	root, name, err := reportTarget(repo, "")
	if err != nil || root != repo || name != "GRAPH_REPORT.md" {
		t.Fatalf("default: %q %q %v", root, name, err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".codeboard"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".codeboard", "config"), []byte("report = docs/GRAPH.md\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if root, name, err = reportTarget(repo, ""); err != nil || root != repo || name != filepath.Join("docs", "GRAPH.md") {
		t.Fatalf("configured: %q %q %v", root, name, err)
	}
	out := filepath.Join(t.TempDir(), "elsewhere.md")
	if root, name, err = reportTarget(repo, out); err != nil || filepath.Join(root, name) != out {
		t.Fatalf("explicit: %q %q %v", root, name, err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".codeboard", "config"), []byte("report = ../x.md\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = reportTarget(repo, ""); err == nil {
		t.Fatal("an escaping report path was accepted")
	}
}
