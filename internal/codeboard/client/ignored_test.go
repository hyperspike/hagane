package client

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-git/v5"
)

// TestIgnored: .gitignore files at any depth and .git/info/exclude, for
// paths relative to the working tree or to a directory inside it.
func TestIgnored(t *testing.T) {
	dir := t.TempDir()
	if _, err := git.PlainInit(dir, false); err != nil {
		t.Fatal(err)
	}
	for rel, content := range map[string]string{
		".gitignore":         "*.log\n",
		"desktop/.gitignore": "target/\n",
		".git/info/exclude":  "scratch/\n",
	} {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	ignored, err := repo.Ignored(dir)
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]bool{
		"desktop/target/debug/build/out/ssl.h": true, // Cargo's build output
		"desktop/src/main.rs":                  false,
		"target/x.rs":                          false, // desktop/.gitignore only covers desktop
		"build.log":                            true,
		"scratch/notes.md":                     true,
		"inspect/scan.go":                      false,
	} {
		if got := ignored(rel); got != want {
			t.Errorf("ignored(%q) = %v, want %v", rel, got, want)
		}
	}
	sub, err := repo.Ignored(filepath.Join(dir, "desktop"))
	if err != nil {
		t.Fatal(err)
	}
	if !sub("target/debug/ssl.h") || sub("src/main.rs") {
		t.Error("paths relative to desktop/ are not matched as desktop/...")
	}
	if _, err := repo.Ignored(t.TempDir()); err == nil {
		t.Error("a directory outside the working tree was accepted")
	}
}
