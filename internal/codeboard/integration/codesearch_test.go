package integration

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// searchRepo has identifiers that full-text and LIKE handle badly: camelCase,
// snake_case, dotted qualified names and nested paths.
func searchRepo() []codegraph.File {
	file := func(path string, nodes ...codegraph.Node) codegraph.File {
		f := codegraph.File{Path: path, Language: "go", Nodes: []codegraph.Node{{Key: path, Kind: "file", Name: path}}}
		for _, n := range nodes {
			n.Key = path + "::" + n.Name
			f.Nodes = append(f.Nodes, n)
		}
		return f
	}
	return []codegraph.File{
		file("internal/config/parse.go",
			codegraph.Node{Kind: "function", Name: "parseConfigFile", QualifiedName: "config.parseConfigFile"},
			codegraph.Node{Kind: "function", Name: "validate_scope_path", QualifiedName: "config.validate_scope_path"}),
		file("internal/graph/cache.go",
			codegraph.Node{Kind: "method", Name: "Evict", QualifiedName: "graph.LoadGraphCache.Evict"},
			codegraph.Node{Kind: "type", Name: "LoadGraphCache", QualifiedName: "graph.LoadGraphCache"}),
		file("internal/mirror/export.go",
			codegraph.Node{Kind: "function", Name: "exportCommitLog", QualifiedName: "mirror.exportCommitLog"}),
	}
}

func TestFuzzyFindNodes(t *testing.T) {
	f := newGraphFixture(t)
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: searchRepo()})
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments"), Ref: "main"}
	ctx := context.Background()

	for _, c := range []struct {
		query, want string
		kinds       []string
	}{
		{"parsConfg", "internal/config/parse.go::parseConfigFile", nil},             // typo
		{"PARSECONFIG", "internal/config/parse.go::parseConfigFile", nil},           // case
		{"graphcache", "internal/graph/cache.go::LoadGraphCache", []string{"type"}}, // camelCase fragment
		{"scope_path", "internal/config/parse.go::validate_scope_path", nil},        // snake_case fragment
		{"LoadGraphCache.Evict", "internal/graph/cache.go::Evict", nil},             // qualified name
		{"mirror/export", "internal/mirror/export.go", []string{"file"}},            // path fragment
	} {
		_, got, err := f.graphs.FuzzyFindNodes(ctx, f.writer, ref, c.query, c.kinds, "", 5)
		if err != nil {
			t.Fatalf("%q: %v", c.query, err)
		}
		if len(got) == 0 || got[0].Key != c.want {
			t.Errorf("%q: top match = %v, want %s", c.query, matchKeys(got), c.want)
			continue
		}
		if s := got[0].Similarity; s == nil || *s < codegraph.DefaultMinSimilarity || *s > 1 {
			t.Errorf("%q: similarity %v outside [%v, 1]", c.query, s, codegraph.DefaultMinSimilarity)
		}
		for i := 1; i < len(got); i++ {
			if *got[i].Similarity > *got[i-1].Similarity {
				t.Errorf("%q: results not ordered by similarity: %v", c.query, got)
			}
		}
	}

	if _, got, err := f.graphs.FuzzyFindNodes(ctx, f.writer, ref, "zzqxwv", nil, "", 5); err != nil || len(got) != 0 {
		t.Errorf("unrelated query: got %v, %v; want no matches", matchKeys(got), err)
	}
	var ve *access.ValidationError
	if _, _, err := f.graphs.FuzzyFindNodes(ctx, f.writer, ref, " ab ", nil, "", 5); !errors.As(err, &ve) {
		t.Errorf("two-character query: err = %v, want a validation error", err)
	}

	// A principal who cannot read the scope gets no results, not someone
	// else's nodes.
	outsider := f.member(t, "Billing reader", "acme/platform/billing", testdb.Reader, false)
	if _, got, err := f.graphs.FuzzyFindNodes(ctx, outsider, ref, "parseConfigFile", nil, "", 5); err == nil || len(got) != 0 {
		t.Errorf("outsider: got %v, err %v; want an error and no nodes", matchKeys(got), err)
	}
}

func matchKeys(ns []codegraph.NodeView) []string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = n.Key
	}
	return out
}

// TestFindNodesFallsBackToFuzzy: FindNodes keeps exact, prefix and substring
// matches first and only falls back to trigram matches, marked with a
// similarity, when those find nothing.
func TestFindNodesFallsBackToFuzzy(t *testing.T) {
	f := newGraphFixture(t)
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: searchRepo()})
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments"), Ref: "main"}
	ctx := context.Background()
	find := func(query string, kinds ...string) []codegraph.NodeView {
		t.Helper()
		_, got, err := f.graphs.FindNodes(ctx, f.writer, ref, query, kinds, "", 5)
		if err != nil {
			t.Fatalf("FindNodes %q: %v", query, err)
		}
		return got
	}

	// A substring match exists, so no approximate matches are mixed in.
	got := find("configfile")
	if len(got) != 1 || got[0].Key != "internal/config/parse.go::parseConfigFile" || got[0].Similarity != nil {
		t.Fatalf("substring query: %v (similarity %v), want only parseConfigFile without similarity", matchKeys(got), got)
	}
	// A typo matches nothing literally, so trigram matches are returned.
	got = find("parsConfg", "function")
	if len(got) == 0 || got[0].Key != "internal/config/parse.go::parseConfigFile" || got[0].Similarity == nil {
		t.Fatalf("typo query: %v, want parseConfigFile first with a similarity", matchKeys(got))
	}
	for _, n := range got {
		if n.Kind != "function" {
			t.Errorf("typo query with kinds=[function] returned a %s: %s", n.Kind, n.Key)
		}
	}
	// Too short for trigrams: no fallback, and no error.
	if got := find("zq"); len(got) != 0 {
		t.Errorf("short unmatched query: %v, want nothing", matchKeys(got))
	}
}

// TestFindNodesWithinAPath: path_prefix keeps a common name to the files
// under one path, for exact, substring and approximate matches alike, and
// takes LIKE wildcards in the prefix literally.
func TestFindNodesWithinAPath(t *testing.T) {
	f := newGraphFixture(t)
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: searchRepo()})
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments"), Ref: "main"}
	ctx := context.Background()
	find := func(query, prefix string) []string {
		t.Helper()
		_, got, err := f.graphs.FindNodes(ctx, f.writer, ref, query, nil, prefix, 20)
		if err != nil {
			t.Fatalf("FindNodes %q in %q: %v", query, prefix, err)
		}
		return matchKeys(got)
	}
	// "e" is in every file's names; the prefix keeps graph's.
	all, graph := find("e", ""), find("e", "./internal/graph")
	if len(all) <= len(graph) || len(graph) == 0 {
		t.Fatalf("prefix did not narrow: all %v, internal/graph %v", all, graph)
	}
	for _, k := range graph {
		if !strings.HasPrefix(k, "internal/graph/") {
			t.Errorf("%s is outside internal/graph/", k)
		}
	}
	// The approximate fallback is narrowed the same way.
	if got := find("parsConfg", "internal/config/"); len(got) == 0 || got[0] != "internal/config/parse.go::parseConfigFile" {
		t.Errorf("typo within internal/config/: %v", got)
	}
	if got := find("parsConfg", "internal/mirror/"); len(got) != 0 {
		t.Errorf("typo within internal/mirror/: %v, want nothing", got)
	}
	// _ is not a wildcard.
	if got := find("e", "internal/gr_ph/"); len(got) != 0 {
		t.Errorf("internal/gr_ph/ matched %v", got)
	}
}
