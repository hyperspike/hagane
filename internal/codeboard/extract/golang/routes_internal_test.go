package golang

import (
	"context"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// TestDuplicateDeclaration: a type declared twice in a package (invalid
// code) is skipped rather than crashing the extraction.
func TestDuplicateDeclaration(t *testing.T) {
	files, _, err := Extractor{}.Extract(context.Background(), extract.Options{Root: "testdata/dupdecl"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range files {
		for _, n := range f.Nodes {
			if n.Key == "p::F" {
				found = true
			}
		}
	}
	if !found {
		t.Error("p::F missing")
	}
}
