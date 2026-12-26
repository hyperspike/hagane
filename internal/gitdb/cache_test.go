package gitdb_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/gitdb"
)

// A comparison of two commit ids is cached, mergeability apart; one that
// names a branch isn't; and a hit answers as gitdb did.
func TestCompareCached(t *testing.T) {
	t.Parallel()
	g, plain := start(t)
	k := newRepo(t, plain, "cached", false)
	first := g.Push(t, "acme/cached", "main", map[string]string{"a.txt": "a\n"})
	second := g.Push(t, "acme/cached", "main", map[string]string{"a.txt": "b\n", "b.txt": "b\n"})
	results := cache.NewMemoryResults(100, 0)
	a, err := gitdb.New(gitdb.Config{Addr: g.APIAddr, Token: g.ForgeToken, Insecure: true, Results: results})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })

	want, _, err := plain.CompareView(ctx, k, first, second, true, false)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, _, err := a.CompareView(ctx, k, first, second, true, false)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("cached compare:\n%+v (%v)\nwant\n%+v", got, err, want)
		}
	}
	if _, _, err := a.CompareView(ctx, k, first, second, true, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.CompareView(ctx, k, first, "main", true, false); err != nil {
		t.Fatal(err)
	}
	key := func(mergeable bool) string {
		return fmt.Sprintf("hagane:c:compare:v1:%d:%s:%s:true:%t", k.GitdbID, first, second, mergeable)
	}
	if got, want := results.Keys(), []string{key(false), key(true)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("cached %q, want %q (by ids only, mergeable apart)", got, want)
	}
}

// Reads by branch are cached by the commit the branch names: a push is
// seen at once, and the generation is the repo's now, for ETags.
func TestReadsByBranchCached(t *testing.T) {
	t.Parallel()
	g, plain := start(t)
	k := newRepo(t, plain, "branchy", false)
	first := g.Push(t, "acme/branchy", "main", map[string]string{"main.go": "package main\n\nfunc main() {}\n"})
	results := cache.NewMemoryResults(100, 0)
	a, err := gitdb.New(gitdb.Config{Addr: g.APIAddr, Token: g.ForgeToken, Insecure: true, Results: results})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })

	tv, p1, err := a.TreeView(ctx, k, "main", "", "", 50, true)
	if err != nil || tv.CommitId != first || p1.Generation == 0 {
		t.Fatalf("tree at main: %s %+v %v, want %s", tv.CommitId, p1, err, first)
	}
	want, _, err := plain.TreeView(ctx, k, "main", "", "", 50, true)
	if err != nil {
		t.Fatal(err)
	}
	if again, _, err := a.TreeView(ctx, k, "main", "", "", 50, true); err != nil || !reflect.DeepEqual(again, want) {
		t.Fatalf("cached tree:\n%+v (%v)\nwant\n%+v", again, err, want)
	}
	bl, _, err := a.Blame(ctx, k, "main", "main.go", 0, 0)
	if err != nil || bl.CommitId != first || len(bl.Ranges) == 0 {
		t.Fatalf("blame: %+v %v", bl, err)
	}
	if wantBl, _, _ := plain.Blame(ctx, k, "main", "main.go", 0, 0); !reflect.DeepEqual(bl, wantBl) {
		t.Fatalf("cached blame:\n%+v\nwant\n%+v", bl, wantBl)
	}
	if _, err := a.Languages(ctx, k, "main"); err != nil {
		t.Fatal(err)
	}
	if got := len(results.Keys()); got != 3 {
		t.Fatalf("cached %q, want a tree, a blame and languages", results.Keys())
	}

	second := g.Push(t, "acme/branchy", "main", map[string]string{"main.go": "package main\n\nfunc main() { println(1) }\n"})
	tv, p2, err := a.TreeView(ctx, k, "main", "", "", 50, true)
	if err != nil || tv.CommitId != second || p2.Generation <= p1.Generation {
		t.Fatalf("tree at main after a push: %s %+v %v, want %s past %+v", tv.CommitId, p2, err, second, p1)
	}
	if bl, _, err := a.Blame(ctx, k, "main", "main.go", 0, 0); err != nil || bl.CommitId != second {
		t.Fatalf("blame after a push: %s %v, want %s", bl.CommitId, err, second)
	}
	// A ref gitdb can't resolve is the read's own error.
	if _, _, err := a.TreeView(ctx, k, "no-such-branch", "", "", 50, false); err == nil {
		t.Fatal("a tree at a missing branch")
	}
	_, _, perr := plain.TreeView(ctx, k, "no-such-branch", "", "", 50, false)
	if _, _, err := a.TreeView(ctx, k, "no-such-branch", "", "", 50, false); err.Error() != perr.Error() {
		t.Fatalf("missing branch: %v, want %v", err, perr)
	}
}
