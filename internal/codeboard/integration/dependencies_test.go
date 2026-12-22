package integration

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestDependencyGraph: a Cargo workspace's manifests, lockfile and code
// extract to dependency nodes that graph_affected, graph_path and the
// analytics treat as docs/decisions/package-manifests.md says.
func TestDependencyGraph(t *testing.T) {
	ctx := context.Background()
	res, err := extract.Extract(ctx, extract.Options{Root: "../extract/manifest/testdata/cargows"}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f := newGraphFixture(t)
	r := f.ingest(t, f.writer, codegraph.IngestInput{Repo: "cargows", Ref: "main", Extractor: extract.Version,
		Commit: c1, Full: true, Files: res.Files})
	if r.EdgesUnresolved != 0 || r.FieldsRedacted != 0 {
		t.Fatalf("ingest: %+v", r)
	}
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}

	// A transitive dependency, by default depth: proc-macro2 <- syn and
	// serde_derive <- serde <- the app's manifest and code, and through
	// serde_json the library's.
	_, im, err := f.graphs.Affected(ctx, f.writer, ref, "dep:cargo:proc-macro2", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var deps []string
	for _, d := range im.Dependents {
		deps = append(deps, d.Key)
	}
	for _, want := range []string{"dep:cargo:syn", "dep:cargo:serde_derive", "dep:cargo:serde", "dep:cargo:serde_json",
		"Cargo.toml::app", "Cargo.toml", "src/main.rs", "crates/core-lib/Cargo.toml::core-lib", "crates/core-lib/src/lib.rs"} {
		if !slices.Contains(deps, want) {
			t.Errorf("affected by proc-macro2: missing %s in %v", want, deps)
		}
	}

	// What pulls it in: the chain from the package.
	_, path, err := f.graphs.ShortestPath(ctx, f.writer, ref, "Cargo.toml::app", "dep:cargo:proc-macro2", 0, nil, true)
	if err != nil || !path.Found || path.Direction != "forward" || len(path.Steps) != 4 {
		t.Fatalf("path to proc-macro2: %+v %v", path, err)
	}
	if path.Steps[1].Node.Key != "dep:cargo:serde" || path.Steps[2].Node.Key != "dep:cargo:serde_derive" {
		t.Errorf("chain %+v", path.Steps)
	}

	// Hubs and communities leave dependencies out.
	_, hubs, err := f.graphs.Hubs(ctx, f.writer, ref, 50, true, true, true)
	if err != nil || len(hubs) == 0 {
		t.Fatalf("hubs: %v %v", hubs, err)
	}
	for _, h := range hubs {
		if h.Kind == codegraph.DependencyNodeKind {
			t.Errorf("a dependency is a hub: %s", h.Key)
		}
	}
	// Manifest nodes are listed only with files.
	_, hubs, err = f.graphs.Hubs(ctx, f.writer, ref, 50, false, true, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hubs {
		if strings.Contains(h.Key, "Cargo.toml") {
			t.Errorf("a manifest is a hub: %s", h.Key)
		}
	}
	var withCommunity int
	if err := f.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_nodes WHERE kind = 'dependency' AND community IS NOT NULL`).Scan(&withCommunity); err != nil {
		t.Fatal(err)
	}
	if withCommunity != 0 {
		t.Errorf("%d dependency nodes have a community", withCommunity)
	}
	_, n, err := f.graphs.Node(ctx, f.writer, ref, "dep:cargo:syn", 20)
	if err != nil || n.Node.Signature != "syn 1.0.109, 2.0.60" {
		t.Fatalf("syn: %+v %v", n.Node, err)
	}
}
