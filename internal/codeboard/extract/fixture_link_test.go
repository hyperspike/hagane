package extract

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// A fixture directory links to each of its files, up to maxFixtureFiles;
// a larger one links to none. Fixture paths must be under testdata.
func TestFixtureRefs(t *testing.T) {
	fsys := fstest.MapFS{"pkg/a_test.go": {Data: []byte("package pkg")}, "pkg/other/x.txt": {Data: []byte("x")}}
	for i := range maxFixtureFiles {
		fsys[fmt.Sprintf("pkg/testdata/small/f%03d.txt", i)] = &fstest.MapFile{Data: []byte("x")}
	}
	for i := range maxFixtureFiles + 1 {
		fsys[fmt.Sprintf("pkg/testdata/big/f%03d.txt", i)] = &fstest.MapFile{Data: []byte("x")}
	}
	files := []codegraph.File{{Path: "pkg/a_test.go", Nodes: []codegraph.Node{
		{Key: "pkg/a_test.go", Kind: "file"}, {Key: "pkg::TestA", Kind: "function"}}}}
	refs := []Ref{
		{Src: "pkg::TestA", Kind: "references", Fixture: "pkg/testdata/small"},
		{Src: "pkg::TestA", Kind: "references", Fixture: "pkg/testdata/big"},
		{Src: "pkg::TestA", Kind: "references", Fixture: "pkg/other/x.txt"}, // not under testdata
	}
	count := map[string]int{}
	for _, f := range Link(Options{FS: fsys}, files, refs) {
		for _, e := range f.Edges {
			for _, dir := range []string{"pkg/testdata/small/", "pkg/testdata/big/", "pkg/other/"} {
				if strings.HasPrefix(e.Dst, dir) {
					count[dir]++
				}
			}
		}
	}
	if count["pkg/testdata/small/"] != maxFixtureFiles {
		t.Errorf("small fixture directory: %d edges, want %d", count["pkg/testdata/small/"], maxFixtureFiles)
	}
	if count["pkg/testdata/big/"] != 0 || count["pkg/other/"] != 0 {
		t.Errorf("edges %v: a directory over the limit, or a path outside testdata, was linked", count)
	}
}
