// Package extracttest checks extractor output in tests.
package extracttest

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Graph is an extraction indexed for assertions.
type Graph struct {
	Files    []codegraph.File
	Warnings []string
	Nodes    map[string]codegraph.Node
	NodeFile map[string]string
	Edges    map[string]codegraph.Edge // "src -kind-> dst"
}

// Run extracts root with x and checks invariants every extraction must
// hold: unique keys, edges listed under their source's file and pointing at
// emitted keys, sorted and deterministic output, and server-side validity.
func Run(t *testing.T, x extract.Extractor, root string) Graph {
	t.Helper()
	run := func() ([]codegraph.File, []string) {
		files, warnings, err := x.Extract(context.Background(), extract.Options{Root: root})
		if err != nil {
			t.Fatal(err)
		}
		// Environment variables get their nodes from Link, as in Extract.
		return extract.Link(extract.Options{Root: root}, files, nil), warnings
	}
	return check(t, run)
}

// RunAll is Run for several extractors through extract.Extract, so
// cross-language refs (Linkers) are resolved.
func RunAll(t *testing.T, root string, xs ...extract.Extractor) Graph {
	t.Helper()
	return check(t, func() ([]codegraph.File, []string) {
		res, err := extract.Extract(context.Background(), extract.Options{Root: root}, xs...)
		if err != nil {
			t.Fatal(err)
		}
		return res.Files, res.Warnings
	})
}

func check(t *testing.T, run func() ([]codegraph.File, []string)) Graph {
	t.Helper()
	files, warnings := run()
	g := Graph{Files: files, Warnings: warnings, Nodes: map[string]codegraph.Node{}, NodeFile: map[string]string{},
		Edges: map[string]codegraph.Edge{}}
	for _, f := range files {
		for _, n := range f.Nodes {
			if _, dup := g.Nodes[n.Key]; dup {
				t.Fatalf("key %s emitted twice", n.Key)
			}
			g.Nodes[n.Key], g.NodeFile[n.Key] = n, f.Path
		}
	}
	for _, f := range files {
		for _, e := range f.Edges {
			if g.NodeFile[e.Src] != f.Path {
				t.Errorf("edge %s -> %s listed under %s, source is in %s", e.Src, e.Dst, f.Path, g.NodeFile[e.Src])
			}
			if _, ok := g.Nodes[e.Dst]; !ok {
				t.Errorf("edge %s -> %s points at a key never emitted", e.Src, e.Dst)
			}
			g.Edges[e.Src+" -"+e.Kind+"-> "+e.Dst] = e
		}
	}
	if !slices.IsSortedFunc(files, func(a, b codegraph.File) int { return strings.Compare(a.Path, b.Path) }) {
		t.Error("files not sorted")
	}
	again, _ := run()
	a, _ := json.Marshal(files)
	b, _ := json.Marshal(again)
	if string(a) != string(b) {
		t.Error("extraction is not deterministic")
	}
	in := codegraph.IngestInput{Repo: "r", Ref: "main", Commit: strings.Repeat("a", 40), Full: true, Extractor: extract.Version, Files: files}
	if err := codegraph.Validate(in); err != nil {
		t.Errorf("server would reject the extraction: %v", err)
	}
	return g
}

// WantEdges checks that each edge ("src -kind-> dst") exists with the given
// provenance ("" for any).
func (g Graph) WantEdges(t *testing.T, want map[string]string) {
	t.Helper()
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		e, ok := g.Edges[k]
		if !ok {
			t.Errorf("missing edge %s", k)
			continue
		}
		if p := want[k]; p != "" && e.Provenance != p {
			t.Errorf("edge %s: provenance %s, want %s", k, e.Provenance, p)
		}
	}
}

// NoEdges checks that none of the edges exist.
func (g Graph) NoEdges(t *testing.T, absent ...string) {
	t.Helper()
	for _, k := range absent {
		if _, ok := g.Edges[k]; ok {
			t.Errorf("unexpected edge %s", k)
		}
	}
}

// WantNodes checks node kinds by key.
func (g Graph) WantNodes(t *testing.T, want map[string]string) {
	t.Helper()
	for key, kind := range want {
		n, ok := g.Nodes[key]
		if !ok {
			t.Errorf("missing node %s", key)
			continue
		}
		if n.Kind != kind {
			t.Errorf("node %s: kind %s, want %s", key, n.Kind, kind)
		}
	}
}

// Dump lists every edge, for debugging a failing test.
func (g Graph) Dump(t *testing.T) {
	t.Helper()
	keys := make([]string, 0, len(g.Edges))
	for k, e := range g.Edges {
		keys = append(keys, k+" ("+e.Provenance+")")
	}
	slices.Sort(keys)
	t.Log("\n" + strings.Join(keys, "\n"))
}
