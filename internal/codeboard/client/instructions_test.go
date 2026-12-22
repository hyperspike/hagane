package client

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeInstructions(t *testing.T) {
	// Appended after existing text, once.
	doc := []byte("# Repository Guidelines\n\nUse gofmt.\n")
	merged := MergeInstructions(doc)
	if !strings.HasPrefix(string(merged), "# Repository Guidelines\n\nUse gofmt.\n\n"+instructionsBegin+"\n## Code graph") {
		t.Fatalf("appended section:\n%s", merged)
	}
	if again := MergeInstructions(merged); string(again) != string(merged) {
		t.Fatalf("merging twice changed the file:\n%s", again)
	}
	// An older section is replaced in place; text after it is kept.
	old := "intro\n\n" + instructionsBegin + "\nold advice\n" + instructionsEnd + "\n\n## Testing\n\nRun make test.\n"
	got := string(MergeInstructions([]byte(old)))
	if strings.Contains(got, "old advice") || !strings.HasPrefix(got, "intro\n\n"+instructionsBegin) || !strings.HasSuffix(got, instructionsEnd+"\n\n## Testing\n\nRun make test.\n") {
		t.Fatalf("replaced section:\n%s", got)
	}
	// A new file is just the section.
	if got := string(MergeInstructions(nil)); !strings.HasPrefix(got, instructionsBegin) {
		t.Fatalf("new file:\n%s", got)
	}
}

func TestInstructionsFile(t *testing.T) {
	dir := t.TempDir()
	if got := InstructionsFile(dir); got != filepath.Join(dir, "AGENTS.md") {
		t.Fatalf("no file: %s", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENT.md"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := InstructionsFile(dir); got != filepath.Join(dir, "AGENT.md") {
		t.Fatalf("AGENT.md only: %s", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := InstructionsFile(dir); got != filepath.Join(dir, "AGENTS.md") {
		t.Fatalf("both: %s", got)
	}
	path := InstructionsFile(dir)
	if changed, err := InstallInstructions(path); err != nil || !changed {
		t.Fatalf("install: %v %v", changed, err)
	}
	if changed, err := InstallInstructions(path); err != nil || changed {
		t.Fatalf("second install changed the file: %v %v", changed, err)
	}
	if b, err := os.ReadFile(path + ".bak"); err != nil || string(b) != "x\n" {
		t.Fatalf("backup: %q %v", b, err)
	}
}
