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
