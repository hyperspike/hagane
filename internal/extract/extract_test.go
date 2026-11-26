package extract

import (
	"context"
	"strings"
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
)

type fakeExtractor struct {
	name  string
	files []codegraph.File
	refs  []Ref
}

func (f fakeExtractor) Name() string { return f.name }

func (f fakeExtractor) Extract(context.Context, Options) ([]codegraph.File, []string, error) {
	return f.files, nil, nil
}

func (f fakeExtractor) ExtractRefs(context.Context, Options) ([]codegraph.File, []Ref, []string, error) {
	return f.files, f.refs, nil, nil
}

// TestKeyCollisionAcrossExtractors: a key a second extractor also emits
// (a Terraform directory's "infra::module" beside a Go declaration
// "module") is dropped from the later output, with the edges into and out
// of it and its refs, instead of making the ingest invalid.
func TestKeyCollisionAcrossExtractors(t *testing.T) {
	goX := fakeExtractor{name: "go", files: []codegraph.File{{Path: "infra/m.go", Nodes: []codegraph.Node{
		{Key: "infra/m.go", Kind: "file", Name: "m.go"}, {Key: "infra::module", Kind: "function", Name: "module"},
	}, Edges: []codegraph.Edge{{Src: "infra/m.go", Dst: "infra::module", Kind: "contains", Provenance: "extracted", Confidence: 100}}}}}
	tfX := fakeExtractor{name: "terraform", files: []codegraph.File{{Path: "infra/main.tf", Nodes: []codegraph.Node{
		{Key: "infra/main.tf", Kind: "file", Name: "main.tf"}, {Key: "infra::module", Kind: "terraform_module", Name: "infra"},
	}, Edges: []codegraph.Edge{
		{Src: "infra::module", Dst: "infra/main.tf", Kind: "contains", Provenance: "extracted", Confidence: 100},
		{Src: "infra/main.tf", Dst: "infra::module", Kind: "references", Provenance: "extracted", Confidence: 100},
	}}}, refs: []Ref{{Src: "infra::module", Kind: "references", Path: "infra/m.go"}}}

	res, err := Extract(context.Background(), Options{Root: t.TempDir()}, goX, tfX)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "infra::module") {
		t.Fatalf("warnings: %v", res.Warnings)
	}
	in := codegraph.IngestInput{Repo: "r", Ref: "main", Commit: strings.Repeat("a", 40), Full: true, Extractor: Version, Files: res.Files}
	if err := codegraph.Validate(in); err != nil {
		t.Fatalf("extraction is invalid: %v", err)
	}
	for _, f := range res.Files {
		if f.Path != "infra/main.tf" {
			continue
		}
		if len(f.Nodes) != 1 {
			t.Errorf("terraform nodes: %+v", f.Nodes)
		}
		// Its edges meant its own node, not Go's, so they go too.
		if len(f.Edges) != 0 {
			t.Errorf("terraform edges: %+v", f.Edges)
		}
	}
}
