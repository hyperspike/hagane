package client

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sampleReport = "# Graph report: shop@main\n\nCommit `abc`.\n"

func TestWriteReportFileAtomicAndUnchanged(t *testing.T) {
	root := t.TempDir()
	changed, err := WriteReportFile(root, "GRAPH_REPORT.md", []byte(sampleReport), false)
	if err != nil || !changed {
		t.Fatalf("first write: changed=%v err=%v", changed, err)
	}
	p := filepath.Join(root, "GRAPH_REPORT.md")
	if b, _ := os.ReadFile(p); string(b) != sampleReport {
		t.Fatalf("content %q", b)
	}
	before, _ := os.Stat(p)

	// The same content leaves the file, its inode and mtime alone.
	time.Sleep(10 * time.Millisecond)
	changed, err = WriteReportFile(root, "GRAPH_REPORT.md", []byte(sampleReport), false)
	if err != nil || changed {
		t.Fatalf("unchanged write: changed=%v err=%v", changed, err)
	}
	after, _ := os.Stat(p)
	if !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("an unchanged report was rewritten")
	}

	// New content replaces the file by rename: a new inode, and no
	// temporary file is left behind.
	next := sampleReport + "\n## Size\n"
	if changed, err = WriteReportFile(root, "GRAPH_REPORT.md", []byte(next), false); err != nil || !changed {
		t.Fatalf("second write: changed=%v err=%v", changed, err)
	}
	replaced, _ := os.Stat(p)
	if os.SameFile(before, replaced) {
		t.Error("report rewritten in place, not replaced atomically")
	}
	if b, _ := os.ReadFile(p); string(b) != next {
		t.Fatalf("content %q", b)
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 1 {
		t.Errorf("leftover files: %v", entries)
	}
}

func TestWriteReportFileCreatesDirectories(t *testing.T) {
	root := t.TempDir()
	if _, err := WriteReportFile(root, filepath.Join("docs", "graph", "REPORT.md"), []byte(sampleReport), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "docs", "graph", "REPORT.md")); err != nil {
		t.Fatal(err)
	}
}

func TestWriteReportFileRefusesSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "victim.md")
	if err := os.WriteFile(outside, []byte(sampleReport), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "GRAPH_REPORT.md")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if _, err := WriteReportFile(root, "GRAPH_REPORT.md", []byte(sampleReport+"x"), true); err == nil ||
		!strings.Contains(err.Error(), "symlink") {
		t.Fatalf("write through a symlink: %v", err)
	}
	if b, _ := os.ReadFile(outside); string(b) != sampleReport {
		t.Fatal("the symlink's target was changed")
	}
	// A symlinked directory leading out of the root is refused too.
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(root, "docs")); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteReportFile(root, filepath.Join("docs", "new.md"), []byte(sampleReport), false); err == nil {
		t.Fatal("wrote through a symlinked directory out of the root")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(outside), "new.md")); err == nil {
		t.Fatal("a file appeared outside the root")
	}
}

func TestWriteReportFileStaysInsideRoot(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"../GRAPH_REPORT.md", filepath.Join(root, "abs.md"), "a/../../x.md", "", "."} {
		if _, err := WriteReportFile(root, name, []byte(sampleReport), true); err == nil {
			t.Errorf("WriteReportFile(%q) accepted", name)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "GRAPH_REPORT.md")); err == nil {
		t.Fatal("wrote outside the root")
	}
}

func TestWriteReportFileKeepsOtherFiles(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "README.md")
	if err := os.WriteFile(p, []byte("# My project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteReportFile(root, "README.md", []byte(sampleReport), false); !errors.Is(err, ErrNotReport) {
		t.Fatalf("overwrote a file that is not a report: %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "# My project\n" {
		t.Fatal("README.md changed")
	}
	if changed, err := WriteReportFile(root, "README.md", []byte(sampleReport), true); err != nil || !changed {
		t.Fatalf("forced write: %v %v", changed, err)
	}
	if err := os.Mkdir(filepath.Join(root, "dir.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteReportFile(root, "dir.md", []byte(sampleReport), true); err == nil {
		t.Fatal("replaced a directory")
	}
}

func TestReportFileForIsOptIn(t *testing.T) {
	writeConfig := func(t *testing.T, content string) string {
		t.Helper()
		root := t.TempDir()
		if content != "" {
			if err := os.MkdirAll(filepath.Join(root, ".codeboard"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".codeboard", "config"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	env := func(v string) Getenv {
		return func(k string) string {
			if k == "CODEBOARD_CLIENT_REPORT" {
				return v
			}
			return ""
		}
	}
	for _, tc := range []struct {
		config, env, want string
		wantErr           bool
	}{
		{config: "", want: ""},
		{config: "source = off\n", want: ""},
		{config: "report = off\n", want: ""},
		{config: "# report = on\n", want: ""},
		{config: "report = on\n", want: "GRAPH_REPORT.md"},
		{config: "report=ON\n", want: "GRAPH_REPORT.md"},
		{config: "report = on\nreport = off\n", want: ""},
		{config: "report = docs/GRAPH.md\n", want: filepath.Join("docs", "GRAPH.md")},
		{config: "report = on\n", env: "off", want: ""},
		{config: "report = on\n", env: "OFF ", want: ""},
		{config: "report = ../outside.md\n", wantErr: true},
		{config: "report = /etc/motd.md\n", wantErr: true},
		{config: "report = .git/hooks/post-commit.md\n", wantErr: true},
		{config: "report = sub/.GIT/x.md\n", wantErr: true},
		{config: "report = .codeboard/config\n", wantErr: true},
		{config: "report = Makefile\n", wantErr: true},
		{config: `report = docs\x.md` + "\n", wantErr: true},
	} {
		root := writeConfig(t, tc.config)
		got, err := ReportFileFor(root, env(tc.env))
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("config %q env %q: got %q, %v; want %q (error %v)", tc.config, tc.env, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestReportConfigNotReadThroughSymlink(t *testing.T) {
	root := t.TempDir()
	elsewhere := t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "config"), []byte("report = on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(root, ".codeboard")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if got, err := ReportFileFor(root, nil); got != "" || err != nil {
		t.Fatalf("read a config outside the repository: %q %v", got, err)
	}
}
