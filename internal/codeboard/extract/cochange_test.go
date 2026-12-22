package extract_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
)

func fileOf(p, lang string, extra ...codegraph.Node) codegraph.File {
	return codegraph.File{Path: p, Language: lang, Nodes: append([]codegraph.Node{{Key: p, Kind: "file", Name: p}}, extra...)}
}

// TestCoChange: the pair rule of co-change.md, one filter per case.
func TestCoChange(t *testing.T) {
	files := []codegraph.File{
		fileOf("inspect/scan.go", "go"),
		fileOf("desktop/inspect/src/scan.rs", "rust"),
		fileOf("CHANGELOG.md", "markdown"),
		// c.go calls d.go: the graph already explains the pair.
		fileOf("svc/c.go", "go", codegraph.Node{Key: "svc::C", Kind: "function", Name: "C"}),
		{Path: "lib/d.go", Language: "go", Nodes: []codegraph.Node{{Key: "lib/d.go", Kind: "file"}, {Key: "lib::D", Kind: "function", Name: "D"}},
			Edges: []codegraph.Edge{}},
		fileOf("Dockerfile", "dockerfile"),
		fileOf("Dockerfile.rootless", "dockerfile"),
		fileOf("e2e/a.test.js", "javascript"),
		fileOf("e2e/b.test.js", "javascript"),
		fileOf("e2e/c.test.js", "javascript"),
		fileOf("go.mod", "gomod"),
		fileOf("go.sum", "gosum"),
		fileOf("hub/core.go", "go"),
		// A design record changed only with busy code: always with it, but
		// the code mostly changes without it.
		fileOf("docs/decisions/0042-chat.md", "markdown"),
		fileOf("server/chat.rs", "rust"),
		// A document's link explains nothing: a translation and its
		// original still have to change together.
		{Path: "README.md", Language: "markdown", Nodes: []codegraph.Node{{Key: "README.md", Kind: "file"}},
			Edges: []codegraph.Edge{{Src: "README.md", Dst: "README.zh-CN.md", Kind: "references"}}},
		fileOf("README.zh-CN.md", "markdown"),
	}
	files[3].Edges = []codegraph.Edge{{Src: "svc::C", Dst: "lib::D", Kind: "calls"}}
	for i := range 11 {
		files = append(files, fileOf(fmt.Sprintf("spoke%d/x.go", i), "go"))
	}
	fsys := fstest.MapFS{
		"apps/apps.txt":                     {Data: []byte("a\n")},
		"desktop/inspect/apps.txt":          {Data: []byte("a\n")},
		"testdata/fixture.txt":              {Data: []byte("x")},
		"desktop/inspect/testdata/copy.txt": {Data: []byte("x")},
	}
	var history []extract.Commit
	add := func(n int, paths ...string) {
		for range n {
			history = append(history, extract.Commit{Hash: fmt.Sprint(len(history)), Paths: append(paths, "CHANGELOG.md")})
		}
	}
	add(5, "inspect/scan.go", "desktop/inspect/src/scan.rs")
	add(5, "svc/c.go", "lib/d.go")
	add(5, "Dockerfile", "Dockerfile.rootless")
	add(5, "e2e/a.test.js", "e2e/b.test.js", "e2e/c.test.js")
	add(5, "go.mod", "go.sum") // a lock file pairs with nothing
	add(5, "apps/apps.txt", "desktop/inspect/apps.txt")
	add(5, "README.md", "README.zh-CN.md")
	add(5, "docs/decisions/0042-chat.md", "server/chat.rs")
	add(15, "server/chat.rs")
	add(5, "testdata/fixture.txt", "desktop/inspect/testdata/copy.txt")
	for i := range 11 {
		add(5, "hub/core.go", fmt.Sprintf("spoke%d/x.go", i))
	}
	// Three commits together are too few, and a bulk commit does not count.
	add(3, "inspect/scan.go", "hub/core.go")
	bulk := []string{"inspect/scan.go", "Dockerfile"}
	for i := range 60 {
		bulk = append(bulk, fmt.Sprintf("gen/%d.go", i))
	}
	history = append(history, extract.Commit{Hash: "bulk", Paths: bulk})
	for len(history) < 200 {
		history = append(history, extract.Commit{Hash: fmt.Sprint(len(history)), Paths: []string{"elsewhere.txt"}})
	}

	out, why := extract.CoChange(extract.Options{FS: fsys}, files, history)
	if why != "" {
		t.Fatalf("no pairs: %s", why)
	}
	var pairs []string
	bare := map[string]bool{}
	for _, f := range out {
		if f.Path == extract.HistoryPath {
			f.Nodes = slices.DeleteFunc(slices.Clone(f.Nodes), func(n codegraph.Node) bool { return n.Kind == extract.ChurnKind })
			for _, n := range f.Nodes {
				pairs = append(pairs, strings.TrimPrefix(n.Key, "cochange:"))
				// scan.go changed in 8 counted commits, 5 of them with scan.rs.
				conf := map[string]int{"cochange:desktop/inspect/src/scan.rs|inspect/scan.go": 60}[n.Key]
				if conf == 0 {
					conf = 90
				}
				if n.Kind != extract.ChangePairKind || n.Attrs["confidence"] != conf {
					t.Errorf("%s: kind %s, confidence %v", n.Key, n.Kind, n.Attrs["confidence"])
				}
			}
			if len(f.Edges) != 2*len(f.Nodes) {
				t.Errorf("%d edges for %d pairs", len(f.Edges), len(f.Nodes))
			}
			for _, e := range f.Edges {
				if e.Kind != extract.ChangesWith || e.Provenance != "inferred" {
					t.Errorf("edge %+v", e)
				}
			}
		} else if len(f.Nodes) == 1 && f.Language == "" {
			bare[f.Path] = true
		}
	}
	want := []string{
		"Dockerfile|Dockerfile.rootless",              // a copy beside its original
		"README.md|README.zh-CN.md",                   // a translation
		"apps/apps.txt|desktop/inspect/apps.txt",      // copies no extractor reads
		"desktop/inspect/src/scan.rs|inspect/scan.go", // the port
	}
	if strings.Join(pairs, "\n") != strings.Join(want, "\n") {
		t.Errorf("pairs:\n%s\nwant:\n%s", strings.Join(pairs, "\n"), strings.Join(want, "\n"))
	}
	if !bare["apps/apps.txt"] || !bare["desktop/inspect/apps.txt"] || len(bare) != 2 {
		t.Errorf("bare file nodes %v, want the two apps.txt", bare)
	}

	// Too little history gives no pairs.
	if out, why := extract.CoChange(extract.Options{FS: fsys}, files, history[:50]); why == "" || len(out) != len(files) {
		t.Errorf("50 commits: reason %q, %d files", why, len(out))
	}

	// Change frequency, from the same counted commits (code-complexity.md):
	// a power of two at most the count, for extracted files only, with no
	// edges.
	churn := map[string]any{}
	for _, f := range out {
		if f.Path != extract.HistoryPath {
			continue
		}
		for _, n := range f.Nodes {
			if n.Kind == extract.ChurnKind {
				file, _ := n.Attrs["file"].(string)
				if n.Key != extract.ChurnKey(file) {
					t.Errorf("churn node %+v", n)
				}
				churn[file] = n.Attrs["commits"]
			}
		}
		for _, e := range f.Edges {
			if strings.HasPrefix(e.Src, "churn:") {
				t.Errorf("churn edge %+v", e)
			}
		}
	}
	for file, want := range map[string]any{
		"inspect/scan.go": 8,   // 5 with scan.rs and 3 with core.go; the bulk commit does not count
		"Dockerfile":      4,   // 5
		"server/chat.rs":  16,  // 20
		"hub/core.go":     32,  // 58
		"go.sum":          nil, // a lock file
		"apps/apps.txt":   nil, // no extractor produced it
	} {
		if churn[file] != want {
			t.Errorf("churn of %s = %v, want %v", file, churn[file], want)
		}
	}
}

// TestChurn: change frequency is recorded when no files pair, and not for
// files changed in fewer than four counted commits.
func TestChurn(t *testing.T) {
	files := []codegraph.File{fileOf("solo.go", "go"), fileOf("rare.go", "go")}
	var history []extract.Commit
	for i := range 120 {
		history = append(history, extract.Commit{Hash: fmt.Sprint(i), Paths: []string{"solo.go"}})
	}
	for i := range 3 {
		history = append(history, extract.Commit{Hash: fmt.Sprint("r", i), Paths: []string{"rare.go"}})
	}
	out, why := extract.CoChange(extract.Options{FS: fstest.MapFS{}}, files, history)
	if why != "" {
		t.Fatalf("no history file: %s", why)
	}
	h := out[slices.IndexFunc(out, func(f codegraph.File) bool { return f.Path == extract.HistoryPath })]
	if len(h.Nodes) != 1 || h.Nodes[0].Key != extract.ChurnKey("solo.go") || h.Nodes[0].Attrs["commits"] != 64 {
		t.Fatalf("history nodes %+v, want one churn node for solo.go at 64", h.Nodes)
	}
}

// TestMirrorsMark: a codeboard:mirrors comment links its file to the one
// it names, whatever the history.
func TestMirrorsMark(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/mirrors", golang.Extractor{})
	g.WantEdges(t, map[string]string{
		"inspect/scan.go -" + extract.ChangesWith + "-> desktop/src/scan.rs": codegraph.ProvenanceExtracted,
	})
	g.NoEdges(t, "inspect/scan.go -"+extract.ChangesWith+"-> desktop/src/missing.rs")
}

// TestChangeSets: files every two of which pair, and that changed all
// together often enough, are one change set; a triangle of pairs that never
// changed as a whole stays three pairs.
func TestChangeSets(t *testing.T) {
	var files []codegraph.File
	for _, p := range []string{"api/shop.proto", "server/shop.go", "web/shop.ts", "x/p.go", "y/q.go", "z/r.go"} {
		files = append(files, fileOf(p, "go"))
	}
	var history []extract.Commit
	add := func(n int, paths ...string) {
		for range n {
			history = append(history, extract.Commit{Hash: fmt.Sprint(len(history)), Paths: paths})
		}
	}
	add(5, "api/shop.proto", "server/shop.go", "web/shop.ts")
	add(5, "x/p.go", "y/q.go")
	add(5, "y/q.go", "z/r.go")
	add(5, "x/p.go", "z/r.go")
	for len(history) < 200 {
		add(1, "elsewhere.txt")
	}
	out, why := extract.CoChange(extract.Options{FS: fstest.MapFS{}}, files, history)
	if why != "" {
		t.Fatalf("no pairs: %s", why)
	}
	var sets, pairs []string
	for _, f := range out {
		if f.Path != extract.HistoryPath {
			continue
		}
		for _, n := range f.Nodes {
			switch n.Kind {
			case extract.ChangeSetKind:
				sets = append(sets, n.Key)
				if n.Attrs["commits"] != 5 || n.Attrs["confidence"] != 90 {
					t.Errorf("%s attrs %v", n.Key, n.Attrs)
				}
			case extract.ChangePairKind:
				pairs = append(pairs, n.Key)
			}
		}
		members := 0
		for _, e := range f.Edges {
			if e.Kind == codegraph.MemberKind {
				members++
				if !strings.HasPrefix(e.Src, "changeset:") {
					t.Errorf("member edge from %s", e.Src)
				}
			}
		}
		if members != 3 {
			t.Errorf("%d member edges, want 3", members)
		}
	}
	if want := "changeset:api/shop.proto|server/shop.go|web/shop.ts"; len(sets) != 1 || sets[0] != want {
		t.Errorf("sets %v, want [%s]", sets, want)
	}
	if len(pairs) != 6 {
		t.Errorf("pairs %v, want the set's three and the triangle's three", pairs)
	}
}
