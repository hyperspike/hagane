package client

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// TestRepoReopenAfterRepack: a Repo held open (as a watcher's is) cannot
// read commits once git repacks the object store underneath it, which is
// what wedged a watcher with "object not found" on every sync after git
// gc; Reopen recovers.
func TestRepoReopenAfterRepack(t *testing.T) {
	dir := t.TempDir()
	// Another handle stands in for the git CLI committing and repacking.
	other, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := other.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	commit := func(name string) string {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(name); err != nil {
			t.Fatal(err)
		}
		when = when.Add(time.Minute)
		h, err := wt.Commit(name, &git.CommitOptions{Author: &object.Signature{Name: "Dev", Email: "dev@example.com", When: when}})
		if err != nil {
			t.Fatal(err)
		}
		return h.String()
	}
	repack := func() {
		if err := other.RepackObjects(&git.RepackConfig{}); err != nil {
			t.Fatal(err)
		}
	}
	commit("a.go")
	repack()
	r, err := OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	read := func(commit string) error {
		fsys, err := r.TreeFS(commit)
		if err != nil {
			return err
		}
		return fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			_, err = fs.ReadFile(fsys, p)
			return err
		})
	}
	if err := read(commit("b.go")); err != nil {
		t.Fatalf("before the repack: %v", err)
	}

	repack()
	c := commit("c.go")
	if err := read(c); err == nil {
		t.Fatal("the open repository read a commit whose objects were repacked after it opened; " +
			"go-git may now see new packs, so Reopen may be unneeded")
	}
	if err := r.Reopen(); err != nil {
		t.Fatal(err)
	}
	if err := read(c); err != nil {
		t.Fatalf("after Reopen: %v", err)
	}
}
