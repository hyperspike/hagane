package extract_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// TestDocLinks: the rules of doc-history-links.md, one case each.
func TestDocLinks(t *testing.T) {
	generated := fileOf("internal/scan.pb.go", "go")
	generated.Nodes[0].Attrs = map[string]any{"generated": true}
	files := []codegraph.File{
		fileOf("docs/decisions/scan.md", "markdown"),
		fileOf("inspect/scan.go", "go"),
		fileOf("inspect/scan_test.go", "go"),
		generated,
		fileOf("docs/scan.png", "png"),
		fileOf("go.sum", "gosum"),
		fileOf("CHANGELOG.md", "markdown"),
		fileOf("testdata/notes.md", "markdown"),
		fileOf("testdata/input.go", "go"),
		fileOf("docs/decisions/groups.md", "markdown"),
		fileOf("docs/decisions/paths.md", "markdown"),
		fileOf("README.md", "markdown"),
		fileOf("internal/groups.go", "go"),
		fileOf("internal/mixedpath.go", "go"),
		fileOf("internal/hub_score.go", "go"),
		fileOf("internal/install_test.go", "go"),
		fileOf("internal/shared.go", "go"),
		fileOf("server/README.md", "markdown"),
		fileOf("server/leader.go", "go"),
		fileOf("server/api.go", "go"),
		fileOf("server/busy.go", "go"),
		fileOf("docs/ops.md", "markdown"),
		fileOf("web/index.html", "html"),
		fileOf("web/icon.svg", "svg"),
		fileOf("web/main.ts", "typescript"),
		// CoChange's history file: doc links are added to it.
		{Path: extract.HistoryPath, Nodes: []codegraph.Node{{Key: "cochange:a|b", Kind: extract.ChangePairKind, Name: "a ↔ b"}}},
	}
	fsys := fstest.MapFS{
		"docs/decisions/groups.md":  {Data: []byte("# Groups\n\nHyperedges as groups, ranked by hub score. Both name shared state.\n")},
		"docs/decisions/paths.md":   {Data: []byte("# Paths\n\nmixedpath.go turns once. Install the test runner; shared too.\n")},
		"README.md":                 {Data: []byte("groups mixedpath.go hub score install test shared\n")},
		"deploy/codeboard.service":  {Data: []byte("[Unit]\n")},
		"tests/repo.git/objects/ab": {Data: []byte("x")},
	}
	var units []extract.Commit // oldest first here, reversed below
	unit := func(added []string, changed ...string) {
		units = append(units, extract.Commit{Hash: fmt.Sprint(len(units)), Paths: append(slices.Clone(added), changed...), Added: added})
	}
	// Focused: the record and the code it builds, but no image,
	// generated file or lock file.
	unit([]string{"docs/decisions/scan.md", "inspect/scan.go", "inspect/scan_test.go", "internal/scan.pb.go", "docs/scan.png", "go.sum"},
		"CHANGELOG.md")
	// Neither a fixture nor a convention file links to anything.
	unit([]string{"testdata/notes.md", "testdata/input.go"})
	unit([]string{"CHANGELOG.md", "web/main.ts"})
	// Neither an app's HTML page nor an icon is a document.
	unit([]string{"web/index.html", "web/icon.svg", "server/busy.go"})
	// A file no extractor read links as a bare file; a git repository kept
	// as test data does not.
	unit([]string{"docs/ops.md", "deploy/codeboard.service", "tests/repo.git/objects/ab"})
	// Bundled: each added file goes to the document naming it best.
	bulk := []string{"docs/decisions/groups.md", "docs/decisions/paths.md", "README.md", "internal/groups.go",
		"internal/mixedpath.go", "internal/hub_score.go", "internal/install_test.go", "internal/shared.go"}
	var filler []string
	for i := range 50 {
		filler = append(filler, fmt.Sprintf("gen/%d.go", i))
	}
	unit(append(bulk, filler...))
	// Edited: written alone, then kept up to date with leader.go.
	unit([]string{"server/README.md"})
	for range 3 {
		unit(nil, "server/README.md", "server/leader.go")
	}
	unit(nil, "server/leader.go")
	unit(nil, "server/README.md", "server/api.go") // once is too few
	for range 2 {
		unit(nil, "server/README.md", "server/busy.go")
	}
	for range 10 {
		unit(nil, "server/busy.go") // busy.go changes mostly without it
	}
	for range 2 {
		unit(nil, "README.md", "internal/groups.go") // a root document takes no edit links
	}
	slices.Reverse(units)

	out, why := extract.DocLinks(extract.Options{FS: fsys}, files, units)
	if why != "" {
		t.Fatalf("no links: %s", why)
	}
	type link struct{ doc, file, rule string }
	got := map[link]int{}
	var history codegraph.File
	bare := false
	for _, f := range out {
		if f.Path == "deploy/codeboard.service" {
			bare = len(f.Nodes) == 1 && f.Nodes[0].Kind == "file"
		}
		if f.Path != extract.HistoryPath {
			continue
		}
		history = f
		for _, n := range f.Nodes {
			if n.Kind != extract.DocLinkKind {
				continue
			}
			l := link{n.Attrs["document"].(string), n.Attrs["file"].(string), n.Attrs["rule"].(string)}
			got[l] = n.Attrs["confidence"].(int)
			if n.Key != extract.DocLinkKey(l.doc, l.file) {
				t.Errorf("key %q", n.Key)
			}
		}
	}
	want := map[link]int{
		{"docs/decisions/scan.md", "inspect/scan.go", "created"}:         80,
		{"docs/decisions/scan.md", "inspect/scan_test.go", "created"}:    80,
		{"docs/ops.md", "deploy/codeboard.service", "created"}:           80,
		{"docs/decisions/groups.md", "internal/groups.go", "created"}:    60, // stem
		{"docs/decisions/paths.md", "internal/mixedpath.go", "created"}:  60, // file name
		{"docs/decisions/groups.md", "internal/hub_score.go", "created"}: 60, // every word
		{"server/README.md", "server/leader.go", "edited"}:               30, // 3 / (7 + 4 - 3)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("links:\n%v\nwant:\n%v", got, want)
	}
	if !bare {
		t.Error("deploy/codeboard.service has no bare file node")
	}
	if !slices.ContainsFunc(history.Nodes, func(n codegraph.Node) bool { return n.Key == "cochange:a|b" }) {
		t.Error("the change pair was dropped")
	}
	edges := map[string]int{}
	for _, e := range history.Edges {
		edges[e.Kind]++
		if e.Provenance != "inferred" {
			t.Errorf("edge %v not inferred", e)
		}
	}
	if edges[extract.Documents] != len(want) || edges[extract.DocumentedIn] != len(want) {
		t.Errorf("edges: %v", edges)
	}

	// The same history gives the same links, and the input is untouched.
	again, _ := extract.DocLinks(extract.Options{FS: fsys}, files, units)
	if !reflect.DeepEqual(out, again) {
		t.Error("not deterministic")
	}
	if h := files[len(files)-1]; len(h.Nodes) != 1 || len(h.Edges) != 0 {
		t.Errorf("input history file changed: %d nodes, %d edges", len(h.Nodes), len(h.Edges))
	}

	// No history file yet: DocLinks makes one.
	noHistory := slices.DeleteFunc(slices.Clone(files), func(f codegraph.File) bool { return f.Path == extract.HistoryPath })
	made, why := extract.DocLinks(extract.Options{FS: fsys}, noHistory, units)
	if why != "" || !slices.ContainsFunc(made, func(f codegraph.File) bool { return f.Path == extract.HistoryPath }) {
		t.Errorf("no history file made: %q", why)
	}

	// Nothing to link: the files come back unchanged, with the reason.
	same, why := extract.DocLinks(extract.Options{FS: fsys}, files, []extract.Commit{{Hash: "x", Paths: []string{"server/api.go"}}})
	if why == "" || !reflect.DeepEqual(same, files) {
		t.Errorf("without links: %q", why)
	}
}
