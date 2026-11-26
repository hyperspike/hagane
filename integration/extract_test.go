package integration

import (
	"context"
	"slices"
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/languages"
)

// TestExtractAndIngestThisRepository: the extractors' output for a real
// codebase (this one: Go, plus the TypeScript end-to-end tests, Python
// tooling and Markdown documentation) passes ingest validation, resolves every edge, and answers graph
// queries.
func TestExtractAndIngestThisRepository(t *testing.T) {
	res, err := extract.Extract(context.Background(), extract.Options{Root: ".."}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("warnings extracting this repository: %v", res.Warnings)
	}
	langs := map[string]bool{}
	for _, file := range res.Files {
		langs[file.Language] = true
	}
	for _, l := range []string{"go", "typescript", "python", "markdown", "html", "css", "sql", "protobuf", "yaml"} {
		if !langs[l] {
			t.Errorf("no %s files extracted from this repository", l)
		}
	}
	f := newGraphFixture(t)
	r := f.ingest(t, f.writer, codegraph.IngestInput{Repo: "codeboard", Ref: "main", Extractor: extract.Version,
		Commit: c1, Full: true, Files: res.Files})
	if r.EdgesUnresolved != 0 || r.FieldsRedacted != 0 || r.NodesWritten < 1000 {
		t.Fatalf("ingest of this repository: %+v", r)
	}
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	ref := codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "codeboard"}
	_, im, err := f.graphs.Affected(context.Background(), f.writer, ref, "internal/codegraph::validate", 2, 50)
	if err != nil {
		t.Fatal(err)
	}
	var callers []string
	for _, d := range im.Dependents {
		callers = append(callers, d.Key)
	}
	if !slices.Contains(callers, "internal/codegraph::Service.Ingest") {
		t.Fatalf("callers of validate: %v", callers)
	}
	_, path, err := f.graphs.ShortestPath(context.Background(), f.writer, ref, "internal/rpc::graphService.Ingest", "internal/codegraph::validate", 0, []string{"calls"})
	if err != nil || !path.Found || path.Direction != "forward" {
		t.Fatalf("the Ingest RPC should reach validate through calls: %+v %v", path, err)
	}
}
