package actions

import (
	"os"
	"path"
	"path/filepath"
	"testing"
)

// TestRepoWorkflowsLint lints Hagane's own workflows, the ones Hagane runs
// for itself (.forgejo/workflows; docs/dogfood.md), as a push of them would
// be: any problem, error or warning, fails.
func TestRepoWorkflowsLint(t *testing.T) {
	t.Parallel()
	const dir = ".forgejo/workflows"
	root := filepath.Join("..", "..")
	names, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(dir), "*"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, name := range names {
		if !IsWorkflowFile(name) {
			continue
		}
		n++
		b, err := os.ReadFile(name) //nolint:gosec // G304: the repo's own files
		if err != nil {
			t.Fatal(err)
		}
		file := path.Join(dir, filepath.Base(name))
		for _, p := range Lint(file, b, LintOptions{Dir: dir}) {
			t.Errorf("%s:%d:%d %s %s: %s", file, p.Line, p.Column, p.Severity, p.Rule, p.Message)
		}
	}
	if n == 0 {
		t.Fatalf("no workflows in %s", dir)
	}
}
