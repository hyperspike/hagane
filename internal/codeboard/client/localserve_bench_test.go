package client

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/client/graphindex"
)

// BenchmarkLocalFind: graph_find over a snapshot the size of this
// repository's graph (about 23,000 nodes), by the scan of lowercased names
// localserve.go does in place of a name index.
func BenchmarkLocalFind(b *testing.B) {
	const files, perFile = 1800, 13
	snap := graphindex.Snapshot{Commit: "c", Extractor: "x"}
	for f := range files {
		snap.Files = append(snap.Files, graphindex.File{Path: fmt.Sprintf("internal/pkg%d/file%d.go", f%120, f), Language: "go"})
		for n := range perFile {
			name := fmt.Sprintf("Func%dName%d", f, n)
			snap.Nodes = append(snap.Nodes, graphindex.Node{Key: fmt.Sprintf("internal/pkg%d::%s", f%120, name), Kind: "function",
				Name: name, QualifiedName: fmt.Sprintf("pkg%d.%s", f%120, name), File: f, Start: n*10 + 1, End: n*10 + 9})
		}
	}
	path := filepath.Join(b.TempDir(), "g.cbg")
	if err := graphindex.Write(path, snap); err != nil {
		b.Fatal(err)
	}
	ix, err := graphindex.Open(path)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = ix.Close() }()
	v := &localView{ix: ix, stats: localStats{Degrees: make([]int32, ix.Len()), HubScores: make([]float32, ix.Len()),
		Communities: make([]int32, ix.Len())}}
	l := &LocalGraph{}
	for _, q := range []string{"func17name3", "name1", "pkg7"} {
		b.Run(q, func(b *testing.B) {
			for b.Loop() {
				if _, err := l.find(v, map[string]any{"query": q}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
