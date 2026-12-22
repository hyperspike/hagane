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

// TestCheckRulesBaseline: a rule broken at the baseline commit and again,
// in a new place, in the working tree reports one existing and one new
// violation; the rules are the working tree's, though the baseline commit
// has none.
func TestCheckRulesBaseline(t *testing.T) {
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
	write("cmd/main.go", "package main\n\nimport \"example.com/m/db\"\n\nfunc main() { db.Open() }\n")
	if _, err := wt.Add("."); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("base", &git.CommitOptions{Author: &object.Signature{Name: "Dev", Email: "dev@example.com",
		When: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}}); err != nil {
		t.Fatal(err)
	}
	// Uncommitted: a new importer of db, and the rules.
	write("api/api.go", "package api\n\nimport \"example.com/m/db\"\n\nfunc Serve() { db.Open() }\n")
	write(codegraph.RulesPath, "allow db <- svc   # only the service layer opens the database\nforbid db -> svc\n")

	r, err := OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	xs := []extract.Extractor{golang.Extractor{}, rules.Extractor{}}
	res, err := r.CheckRules(context.Background(), RulesOptions{Baseline: "HEAD", Extractors: xs})
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary.Rules != 2 || res.Summary.Violated != 1 || res.Summary.Holds != 1 || res.Summary.New != 1 || !res.Summary.Failing() {
		t.Fatalf("summary %+v; rules %+v", res.Summary, res.Rules)
	}
	vs := res.Rules[0].Violations
	if len(vs) != 2 || vs[0].From != "api" || vs[0].InBaseline || vs[1].From != "cmd" || !vs[1].InBaseline {
		t.Errorf("violations %+v: want api (new) then cmd (baseline)", vs)
	}
	if vs[0].Path[0].File != "api/api.go" || vs[0].Path[0].Line != 3 {
		t.Errorf("hop %+v: want api/api.go:3", vs[0].Path[0])
	}

	// The committed tree has no rules file.
	res, err = r.CheckRules(context.Background(), RulesOptions{Rev: "HEAD", Extractors: xs})
	if err != nil || len(res.Rules) != 0 || res.Summary.Failing() {
		t.Errorf("HEAD: %+v, %v", res, err)
	}
	if _, err := r.CheckRules(context.Background(), RulesOptions{Baseline: "no-such-branch", Extractors: xs}); err == nil {
		t.Error("an unknown baseline should be an error")
	}
}
