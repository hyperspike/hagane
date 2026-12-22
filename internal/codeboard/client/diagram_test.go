package client

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rules"
)

// TestModuleDiff draws an uncommitted change against HEAD: a new package
// importing db against the rules, a changed signature, and a dropped one.
func TestModuleDiff(t *testing.T) {
	dir := t.TempDir()
	g, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := g.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, text string) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/m\n\ngo 1.22\n")
	write("db/db.go", "package db\n\nfunc Open() {}\n")
	write("svc/svc.go", "package svc\n\nimport \"example.com/m/db\"\n\nfunc Run() { db.Open() }\n")
	write("old/old.go", "package old\n\nimport \"example.com/m/svc\"\n\nfunc Legacy() { svc.Run() }\n")
	write(codegraph.RulesPath, "allow db <- svc   # only the service layer opens the database\n")
	if _, err := wt.Add("."); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("base", &git.CommitOptions{Author: &object.Signature{Name: "Dev", Email: "dev@example.com",
		When: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}}); err != nil {
		t.Fatal(err)
	}
	write("api/api.go", "package api\n\nimport \"example.com/m/db\"\n\nfunc Serve() { db.Open() }\n")
	write("svc/svc.go", "package svc\n\nimport \"example.com/m/db\"\n\nfunc Run(n int) { db.Open() }\n")
	if err := os.RemoveAll(filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}

	r, err := OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	xs := []extract.Extractor{golang.Extractor{}, rules.Extractor{}}
	d, _, err := r.ModuleDiff(context.Background(), DiagramOptions{Base: "HEAD", Extractors: xs})
	if err != nil {
		t.Fatal(err)
	}
	status := map[string]string{}
	for _, m := range d.Modules {
		status[m.Key] = m.Status
	}
	for k, want := range map[string]string{"api": codegraph.DiffAdded, "old": codegraph.DiffRemoved, "svc": codegraph.DiffChanged,
		"db": codegraph.DiffUnchanged} {
		if status[k] != want {
			t.Errorf("%s: %q, want %q (modules %v)", k, status[k], want, status)
		}
	}
	if len(d.Introduced) != 1 || d.Introduced[0].From != "api" {
		t.Errorf("introduced %+v", d.Introduced)
	}
	if d.Base.Ref != "HEAD" || len(d.Base.HeadCommit) != 40 || d.Head.Ref != "working tree" {
		t.Errorf("graphs %+v / %+v", d.Base, d.Head)
	}
	if _, _, err := r.ModuleDiff(context.Background(), DiagramOptions{Extractors: xs}); err == nil {
		t.Error("no base: want an error")
	}
}
