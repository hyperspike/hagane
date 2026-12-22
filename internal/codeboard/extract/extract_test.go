package extract

import (
	"context"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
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

// TestSharedFile: two extractors may both produce a file when they give it
// the same language (a Vue component's scripts and its template and
// styles). The files merge under the first extractor's file node, sorted,
// with a shared edge once. Different languages are still an error.
func TestSharedFile(t *testing.T) {
	file := func(lang string, nodes []codegraph.Node, edges ...codegraph.Edge) []codegraph.File {
		return []codegraph.File{{Path: "src/App.vue", Language: lang, Nodes: append([]codegraph.Node{
			{Key: "src/App.vue", Kind: "file", Name: "App.vue", Summary: lang}}, nodes...), Edges: edges}}
	}
	contains := func(dst string) codegraph.Edge {
		return codegraph.Edge{Src: "src/App.vue", Dst: dst, Kind: "contains", Provenance: "extracted", Confidence: 100}
	}
	scripts := fakeExtractor{name: "typescript", files: file("vue",
		[]codegraph.Node{{Key: "src/App.vue::App", Kind: "component", Name: "App"}},
		contains("src/App.vue::App"), contains("src/App.vue::.cart"))}
	styles := fakeExtractor{name: "web", files: file("vue",
		[]codegraph.Node{{Key: "src/App.vue::.cart", Kind: "selector", Name: ".cart"}},
		contains("src/App.vue::.cart"))}

	res, err := Extract(context.Background(), Options{Root: t.TempDir()}, scripts, styles)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 0 || len(res.Files) != 1 {
		t.Fatalf("warnings %v, files %d", res.Warnings, len(res.Files))
	}
	f := res.Files[0]
	var keys []string
	for _, n := range f.Nodes {
		keys = append(keys, n.Key)
	}
	if strings.Join(keys, " ") != "src/App.vue src/App.vue::.cart src/App.vue::App" {
		t.Errorf("nodes %v", keys)
	}
	if f.Nodes[0].Summary != "vue" || len(f.Edges) != 2 {
		t.Errorf("file node %+v, edges %+v", f.Nodes[0], f.Edges)
	}
	in := codegraph.IngestInput{Repo: "r", Ref: "main", Commit: strings.Repeat("a", 40), Full: true, Extractor: Version, Files: res.Files}
	if err := codegraph.Validate(in); err != nil {
		t.Fatalf("merged extraction is invalid: %v", err)
	}

	styles.files[0].Language = "html"
	if _, err := Extract(context.Background(), Options{Root: t.TempDir()}, scripts, styles); err == nil ||
		!strings.Contains(err.Error(), "both produced src/App.vue") {
		t.Errorf("different languages: %v", err)
	}
}

func TestSkipDir(t *testing.T) {
	for dir, want := range map[string]bool{
		".":                         false,
		".github":                   false,
		".git":                      true,
		"_build":                    true,
		"pkg/_private":              true,
		"web/src/pages/_components": false, // Astro: beside the routes
		"src/routes/blog/_parts":    false, // SvelteKit
		"web/src/pages/.cache":      true,
		"src/__tests__":             false,
		"third_party":               true,
	} {
		if got := SkipDir(dir); got != want {
			t.Errorf("SkipDir(%q) = %v, want %v", dir, got, want)
		}
	}
}
