package graphsvc

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
	"github.com/hyperspike/hagane/internal/server"
)

// TestReadsCached: hubs, communities, cycles and the layout read through
// the results cache answer as they do without it, by the graph's version:
// a second read is a hit, and a build makes them new.
func TestReadsCached(t *testing.T) {
	ctx := context.Background()
	d := testdb.NewDB(t)
	cg := codegraph.NewService(d.App)
	const (
		c1 = "1111111111111111111111111111111111111111"
		c2 = "2222222222222222222222222222222222222222"
	)
	tree := map[string]string{
		"go.mod": "module example.com/w\n\ngo 1.22\n",
		"a/a.go": "package a\n\nimport \"example.com/w/b\"\n\nfunc A() { b.B() }\n",
		"b/b.go": "package b\n\nimport \"example.com/w/a\"\n\nfunc B() { a.A() }\n",
		"c/c.go": "package c\n\nfunc C() {}\n",
	}
	more := map[string]string{"d/d.go": "package d\n\nfunc D() {}\n"}
	for k, v := range tree {
		more[k] = v
	}
	git := treeGit{trees: map[string]map[string]string{c1: tree, c2: more}}
	plain := New(cg, nil, git)
	results := cache.NewMemoryResults(1000, 0)
	s := New(cg, nil, git)
	s.Results = results
	repo, org := uuid.New(), uuid.New()
	r := server.GraphRepo{RepoKey: server.RepoKey{ID: repo.String()}, OrgID: org.String()}
	build := func(commit string) {
		t.Helper()
		if _, err := s.Build(ctx, server.GraphBuild{Repo: r, Name: "w", Branch: "main", Commit: commit}); err != nil {
			t.Fatal(err)
		}
	}
	reads := func(s *Service) []any {
		t.Helper()
		h, err := s.Hubs(ctx, r, api.ListGraphHubsParams{Ref: "main", IncludeFiles: true})
		if err != nil {
			t.Fatal(err)
		}
		cm, err := s.Communities(ctx, r, api.ListGraphCommunitiesParams{Ref: "main"})
		if err != nil {
			t.Fatal(err)
		}
		cy, err := s.Cycles(ctx, r, api.ListGraphCyclesParams{Ref: "main"})
		if err != nil {
			t.Fatal(err)
		}
		l, err := s.Layout(ctx, r, api.GetGraphLayoutParams{Ref: "main"})
		if err != nil {
			t.Fatal(err)
		}
		return []any{h, cm, cy, l}
	}
	graphKeys := func() []string {
		var out []string
		for _, k := range results.Keys() {
			if strings.HasPrefix(k, "hagane:c:graph-") {
				out = append(out, k)
			}
		}
		return out
	}

	build(c1)
	want := reads(plain)
	for range 2 {
		if got := reads(s); !reflect.DeepEqual(got, want) {
			t.Fatalf("cached reads differ:\n got %+v\nwant %+v", got, want)
		}
	}
	if n := len(graphKeys()); n != 4 {
		t.Fatalf("%d graph keys, want 4: %v", n, graphKeys())
	}
	if cy := want[2].(api.GraphCycleList); cy.Total != 1 {
		t.Fatalf("want the a↔b cycle, got %+v", cy)
	}

	// A build is a new version: new keys, and the new graph's answers.
	build(c2)
	want = reads(plain)
	if got := reads(s); !reflect.DeepEqual(got, want) {
		t.Fatalf("after a build, cached reads differ:\n got %+v\nwant %+v", got, want)
	}
	if h := want[0].(api.GraphNodeList); h.CommitId != c2 {
		t.Fatalf("hubs are of %s, want %s", h.CommitId, c2)
	}
	if n := len(graphKeys()); n != 8 {
		t.Fatalf("%d graph keys after a build, want 8", n)
	}

	// A graph that isn't there is the read's own error, and nothing is kept.
	if _, err := s.Hubs(ctx, r, api.ListGraphHubsParams{Ref: "nope"}); err == nil {
		t.Fatal("a missing graph's hubs had no error")
	}
	if n := len(graphKeys()); n != 8 {
		t.Fatalf("a missing graph left keys: %v", graphKeys())
	}
}

// A read that answers from another version than its key's isn't kept.
func TestCachedAcrossAnIngest(t *testing.T) {
	ctx := context.Background()
	d := testdb.NewDB(t)
	cg := codegraph.NewService(d.App)
	const c1, c2 = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	tree := map[string]string{"go.mod": "module example.com/w\n\ngo 1.22\n", "a/a.go": "package a\n\nfunc A() {}\n"}
	s := New(cg, nil, treeGit{trees: map[string]map[string]string{c1: tree, c2: {"go.mod": tree["go.mod"], "b/b.go": "package b\n"}}})
	s.Results = cache.NewMemoryResults(100, 0)
	repo := uuid.New()
	r := server.GraphRepo{RepoKey: server.RepoKey{ID: repo.String()}, OrgID: uuid.New().String()}
	for _, c := range []string{c1} {
		if _, err := s.Build(ctx, server.GraphBuild{Repo: r, Name: "w", Branch: "main", Commit: c}); err != nil {
			t.Fatal(err)
		}
	}
	c, err := read(r, "main", "")
	if err != nil {
		t.Fatal(err)
	}
	v, err := cached(ctx, s, hubsKind, c, "x", func(ctx context.Context) (api.GraphNodeList, codegraph.Graph, error) {
		// The ingest lands between the key and the read.
		if _, err := s.Build(ctx, server.GraphBuild{Repo: r, Name: "w", Branch: "main", Commit: c2}); err != nil {
			t.Fatal(err)
		}
		g, err := cg.Version(ctx, c.Caller, c.ref)
		return api.GraphNodeList{CommitId: g.HeadCommit}, g, err
	})
	if err != nil || v.CommitId != c2 {
		t.Fatalf("got %+v, %v", v, err)
	}
	if keys := s.Results.Keys(); len(keys) != 0 {
		t.Fatalf("a read across an ingest was kept: %v", keys)
	}
}
