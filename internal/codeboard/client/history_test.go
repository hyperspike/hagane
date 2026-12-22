package client

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// TestHistory: each commit's diff with its parent, newest first, with paths named as at
// the commit read (renames followed), and cached per commit.
func TestHistory(t *testing.T) {
	dir := t.TempDir()
	r, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	write := func(rel, content string) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(msg string, remove ...string) string {
		for _, rel := range remove {
			if _, err := wt.Remove(rel); err != nil {
				t.Fatal(err)
			}
		}
		if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
			t.Fatal(err)
		}
		when = when.Add(time.Minute)
		h, err := wt.Commit(msg, &git.CommitOptions{Author: &object.Signature{Name: "Dev", Email: "dev@example.com", When: when}})
		if err != nil {
			t.Fatal(err)
		}
		return h.String()
	}
	scan := "package inspect\n\n// Scan scans.\nfunc Scan() {}\n"
	write("inspect/scan.go", scan)
	write("desktop/scan.rs", "pub fn scan() {}\n")
	c1 := commit("Add the scanner and its port")
	write("inspect/scan.go", scan+"\n// v2\n")
	write("desktop/scan.rs", "pub fn scan() {} // v2\n")
	c2 := commit("Change both sides")
	if err := os.MkdirAll(filepath.Join(dir, "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "inspect/scan.go"), filepath.Join(dir, "core/scan.go")); err != nil {
		t.Fatal(err)
	}
	c3 := commit("Move the scanner", "inspect/scan.go")
	write("README.md", "# Scanner\n")
	c4 := commit("Document it")

	repo, err := OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := t.TempDir()
	cache := OpenHistoryCache(filepath.Join(cacheDir, "main.history.json"))
	got, err := repo.History(context.Background(), c4, 10, cache)
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Save(); err != nil {
		t.Fatal(err)
	}
	want := []extract.Commit{
		{Hash: c4, Paths: []string{"README.md"}},
		{Hash: c3, Paths: []string{"core/scan.go"}},
		// Before the move, the scanner is named as it is now.
		{Hash: c2, Paths: []string{"core/scan.go", "desktop/scan.rs"}},
		{Hash: c1, Paths: []string{"core/scan.go", "desktop/scan.rs"}},
	}
	if !reflect.DeepEqual(sorted(got), sorted(want)) {
		t.Fatalf("history:\n%v\nwant:\n%v", got, want)
	}
	// Added paths, named as at c4: the scanner added as inspect/scan.go is
	// core/scan.go; a rename is not an addition.
	added := map[string][]string{}
	for _, c := range got {
		added[c.Hash] = slices.Sorted(slices.Values(c.Added))
	}
	if !slices.Equal(added[c1], []string{"core/scan.go", "desktop/scan.rs"}) || len(added[c2]) != 0 || len(added[c3]) != 0 ||
		!slices.Equal(added[c4], []string{"README.md"}) {
		t.Fatalf("added: %v", added)
	}

	// The limit counts commits, newest first.
	two, err := repo.History(context.Background(), c4, 2, nil)
	if err != nil || len(two) != 2 || two[0].Hash != c4 || two[1].Hash != c3 {
		t.Fatalf("limit 2: %v, %v", two, err)
	}

	// A reopened cache answers without diffing: it holds every commit,
	// and a commit it holds is not diffed again.
	again := OpenHistoryCache(filepath.Join(cacheDir, "main.history.json"))
	if len(again.entries) != 4 {
		t.Fatalf("cache holds %d commits, want 4", len(again.entries))
	}
	again.entries[c4] = []change{{Path: "cached.txt"}}
	got, err = repo.History(context.Background(), c4, 10, again)
	if err != nil || got[0].Paths[0] != "cached.txt" {
		t.Fatalf("cached history: %v, %v", got, err)
	}

	// A cache file of the first format (a bare map, no added flags) is
	// rebuilt rather than read.
	if err := os.WriteFile(again.file, []byte(`{"`+c4+`":[{"p":"old.txt"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	old := OpenHistoryCache(filepath.Join(cacheDir, "main.history.json"))
	if len(old.entries) != 0 || !old.dirty {
		t.Fatalf("old cache read: %v", old.entries)
	}

	// A side branch merged back: its commit counts, the merge does not.
	if err := wt.Checkout(&git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName("side"), Create: true}); err != nil {
		t.Fatal(err)
	}
	write("desktop/scan.rs", "pub fn scan() {} // side\n")
	side := commit("Change the port on a branch")
	if err := wt.Checkout(&git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName("master")}); err != nil {
		t.Fatal(err)
	}
	write("docs.md", "# Docs\n")
	main := commit("Add docs")
	write("desktop/scan.rs", "pub fn scan() {} // side\n")
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	when = when.Add(time.Minute)
	merge, err := wt.Commit("Merge side", &git.CommitOptions{Parents: []plumbing.Hash{plumbing.NewHash(main), plumbing.NewHash(side)},
		Author: &object.Signature{Name: "Dev", Email: "dev@example.com", When: when}})
	if err != nil {
		t.Fatal(err)
	}
	got, err = repo.History(context.Background(), merge.String(), 3, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Hash != main || got[1].Hash != side || got[2].Hash != c4 ||
		!slices.Equal(got[1].Paths, []string{"desktop/scan.rs"}) {
		t.Fatalf("history through a merge: %v", got)
	}

	// Units follow the first parent: the merge is one unit with what it
	// brought in, the branch's own commit is not one.
	mcache := OpenHistoryCache(filepath.Join(cacheDir, "merged.history.json"))
	units, err := repo.Units(context.Background(), merge.String(), 10, mcache)
	if err != nil {
		t.Fatal(err)
	}
	var hashes []string
	for _, u := range units {
		hashes = append(hashes, u.Hash)
	}
	if !slices.Equal(hashes, []string{merge.String(), main, c4, c3, c2, c1}) ||
		!slices.Equal(units[0].Paths, []string{"desktop/scan.rs"}) || !slices.Equal(units[1].Added, []string{"docs.md"}) {
		t.Fatalf("units: %v", units)
	}
	if err := mcache.Save(); err != nil {
		t.Fatal(err)
	}
	if reopened := OpenHistoryCache(filepath.Join(cacheDir, "merged.history.json")); len(reopened.entries) != 6 {
		t.Fatalf("units cache holds %d commits, want 6", len(reopened.entries))
	}
	if two, err := repo.Units(context.Background(), merge.String(), 2, nil); err != nil || len(two) != 2 {
		t.Fatalf("units limit 2: %v, %v", two, err)
	}
}

func sorted(cs []extract.Commit) []extract.Commit {
	out := make([]extract.Commit, len(cs))
	for i, c := range cs {
		ps := slices.Clone(c.Paths)
		slices.Sort(ps)
		out[i] = extract.Commit{Hash: c.Hash, Paths: ps}
	}
	return out
}
