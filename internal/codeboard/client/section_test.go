package client

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const guideMD = `---
title: Guide
---
# Guide

Intro paragraph.

## Setup

Install it.

### Linux

Use the package.

## Usage

Run it.

## Setup

A second setup section.
`

func writeRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{"docs/guide.md": guideMD, "README.md": "# Readme\n\n## Usage\n\nSee the guide.\n"} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestReadSection(t *testing.T) {
	root := writeRepo(t)
	ctx := context.Background()

	// A section runs to the next heading of its level, subsections included.
	s, err := ReadSection(ctx, root, "docs/guide.md::setup", 0)
	if err != nil {
		t.Fatal(err)
	}
	if s.Start != 8 || s.End != 14 || !strings.HasPrefix(s.Text, "## Setup\n") || !strings.Contains(s.Text, "Use the package.") ||
		strings.Contains(s.Text, "Usage") || s.Title != "Guide › Setup" {
		t.Fatalf("setup: %+v", s)
	}
	// Repeated headings get -1, -2 keys, as in the graph.
	if s, err := ReadSection(ctx, root, "docs/guide.md::setup-1", 0); err != nil || !strings.Contains(s.Text, "second setup") {
		t.Fatalf("second setup: %+v, %v", s, err)
	}
	// A whole document, after its front matter.
	if s, err := ReadSection(ctx, root, "docs/guide.md", 0); err != nil || s.Start != 4 || !strings.HasPrefix(s.Text, "# Guide") {
		t.Fatalf("whole document: %+v, %v", s, err)
	}
	// By title: unique, ambiguous, missing.
	if s, err := ReadSection(ctx, root, "linux", 0); err != nil || s.Key != "docs/guide.md::linux" {
		t.Fatalf("by title: %+v, %v", s, err)
	}
	var amb *AmbiguousSectionError
	if _, err := ReadSection(ctx, root, "Usage", 0); !errors.As(err, &amb) || len(amb.Keys) != 2 {
		t.Fatalf("ambiguous title: %v", err)
	}
	if _, err := ReadSection(ctx, root, "Nowhere", 0); !errors.Is(err, ErrSectionNotFound) {
		t.Fatalf("missing title: %v", err)
	}
	if _, err := ReadSection(ctx, root, "docs/guide.md::gone", 0); !errors.Is(err, ErrSectionNotFound) {
		t.Fatalf("missing key: %v", err)
	}
	// Truncation says where the rest is.
	if s, err := ReadSection(ctx, root, "docs/guide.md::setup", 20); err != nil || !s.Truncated || !strings.Contains(s.Note, "lines 10-14") {
		t.Fatalf("truncated: %+v, %v", s, err)
	}
	// Nothing outside the repository, and only Markdown.
	outside := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(outside, []byte("# Secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link.md")); err != nil {
		t.Fatal(err)
	}
	for _, sel := range []string{"../secret.md", "/etc/passwd.md", "link.md", "docs/guide.txt::x", ""} {
		if s, err := ReadSection(ctx, root, sel, 0); err == nil {
			t.Errorf("%q: read %+v", sel, s)
		}
	}
}
