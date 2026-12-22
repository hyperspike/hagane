package golang

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

type graph struct {
	files    []codegraph.File
	warnings []string
	nodes    map[string]codegraph.Node
	nodeFile map[string]string
	edges    map[string]codegraph.Edge // "src -kind-> dst"
}

func extractShop(t *testing.T) graph {
	t.Helper()
	files, warnings, err := Extractor{}.Extract(context.Background(), extract.Options{Root: "testdata/shop"})
	if err != nil {
		t.Fatal(err)
	}
	g := graph{files: files, warnings: warnings, nodes: map[string]codegraph.Node{}, nodeFile: map[string]string{},
		edges: map[string]codegraph.Edge{}}
	for _, f := range files {
		for _, n := range f.Nodes {
			if _, dup := g.nodes[n.Key]; dup {
				t.Fatalf("key %s emitted twice", n.Key)
			}
			g.nodes[n.Key], g.nodeFile[n.Key] = n, f.Path
		}
	}
	for _, f := range files {
		for _, e := range f.Edges {
			g.edges[e.Src+" -"+e.Kind+"-> "+e.Dst] = e
		}
	}
	return g
}

func TestExtractShopNodes(t *testing.T) {
	g := extractShop(t)
	for key, want := range map[string]struct{ kind, file string }{
		"cart":                    {"package", "cart/cart.go"},
		"cart/cart.go":            {"file", "cart/cart.go"},
		"cart::Store":             {"interface", "cart/cart.go"},
		"cart::Store.Get":         {"method", "cart/cart.go"},
		"cart::Item":              {"struct", "cart/cart.go"},
		"cart::memStore":          {"struct", "cart/cart.go"},
		"cart::memStore.Get":      {"method", "cart/cart.go"},
		"cart::New":               {"function", "cart/cart.go"},
		"cart::ErrMissing":        {"variable", "cart/cart.go"},
		"cart::init@cart.go#1":    {"function", "cart/cart.go"},
		"cart::init@cart.go#2":    {"function", "cart/cart.go"},
		"cart::TestGet":           {"function", "cart/cart_test.go"},
		"cart_test":               {"package", "cart/external_test.go"},
		"cart_test::TestExternal": {"function", "cart/external_test.go"},
		"api::Server":             {"struct", "api/api.go"},
		"api::Server.Lookup":      {"method", "api/api.go"},
		"api::Default":            {"variable", "api/api.go"},
		"api::NewServer":          {"function", "api/api.go"},
		"other::A":                {"function", "other/a.go"},
	} {
		n, ok := g.nodes[key]
		if !ok {
			t.Errorf("node %s missing", key)
			continue
		}
		if n.Kind != want.kind || g.nodeFile[key] != want.file {
			t.Errorf("node %s: kind %s in %s, want %s in %s", key, n.Kind, g.nodeFile[key], want.kind, want.file)
		}
	}
	get := g.nodes["cart::memStore.Get"]
	if get.Signature != "func (m *memStore) Get(id string) (Item, error)" || get.Summary != "Get returns the item." ||
		get.StartLine != 25 || get.EndLine != 32 || get.QualifiedName != "cart.memStore.Get" {
		t.Errorf("memStore.Get = %+v", get)
	}
	if s := g.nodes["api::Default"].Signature; s != "var Default *Server" {
		t.Errorf("Default signature %q", s)
	}
	if s := g.nodes["cart::Store"].Signature; s != "type Store interface" {
		t.Errorf("Store signature %q", s)
	}
	if g.nodes["cart"].QualifiedName != "example.com/shop/cart" || g.nodes["cart"].Summary != "Package cart stores items." {
		t.Errorf("package node = %+v", g.nodes["cart"])
	}
	if g.nodes["cart::TestGet"].Attrs["test"] != true {
		t.Error("test function not marked as test")
	}
	// Excluded by the fixed linux/amd64 build context, whatever the host.
	if _, ok := g.nodes["api::WindowsOnly"]; ok {
		t.Error("api_windows.go was extracted")
	}
	// The conflicting package in other/ is skipped with a warning.
	if _, ok := g.nodes["other::B"]; ok || !slices.ContainsFunc(g.warnings, func(w string) bool { return strings.Contains(w, "other/b.go") }) {
		t.Errorf("conflicting package: warnings %v", g.warnings)
	}
}

func TestExtractShopEdges(t *testing.T) {
	g := extractShop(t)
	for _, want := range []string{
		"cart -contains-> cart/cart.go",
		"cart/cart.go -contains-> cart::New",
		"cart::Store -method-> cart::Store.Get",
		"cart::memStore -method-> cart::memStore.Get",
		"cart::memStore.Get -references-> cart::ErrMissing",
		"cart::memStore.Get -references-> cart::Item",
		"cart::New -references-> cart::memStore",
		"cart::TestGet -calls-> cart::New",
		"cart::TestGet -calls-> cart::Store.Get",
		"cart_test::TestExternal -calls-> cart::New",
		"cart/external_test.go -imports-> cart",
		"api/api.go -imports-> cart",
		"api::Server -references-> cart::Store",
		"api::Server.Lookup -calls-> cart::Store.Get",
		"api::NewServer -calls-> cart::New",
		"api::Default -calls-> api::NewServer",
		"cart::memStore -implements-> cart::Store",
		// A call through Store.Get can run memStore.Get.
		"cart::Store.Get -indirect_call-> cart::memStore.Get",
	} {
		if _, ok := g.edges[want]; !ok {
			t.Errorf("edge %s missing", want)
		}
	}
	for _, unwanted := range []string{
		// Same method name, different signature.
		"api::Server -implements-> cart::Store",
		// An interface does not implement itself.
		"cart::Store -implements-> cart::Store",
		// Nor does a call through it dispatch to itself, or to a method
		// of the same name on a type that does not implement it.
		"cart::Store.Get -indirect_call-> cart::Store.Get",
		"cart::Store.Get -indirect_call-> api::Server.Get",
	} {
		if _, ok := g.edges[unwanted]; ok {
			t.Errorf("edge %s should not exist", unwanted)
		}
	}
	if e := g.edges["api::Server.Lookup -calls-> cart::Store.Get"]; e.Line != 23 || e.Provenance != codegraph.ProvenanceExtracted || e.Confidence != 100 {
		t.Errorf("Lookup call edge = %+v", e)
	}
	if e := g.edges["cart::memStore -implements-> cart::Store"]; e.Provenance != codegraph.ProvenanceInferred {
		t.Errorf("implements edge = %+v", e)
	}
	if e := g.edges["cart::Store.Get -indirect_call-> cart::memStore.Get"]; e.Provenance != codegraph.ProvenanceInferred || e.Confidence != 90 {
		t.Errorf("indirect_call edge = %+v", e)
	}

	// The NOTE comment becomes a rationale node for the method it sits in.
	var rationale string
	for k, n := range g.nodes {
		if n.Kind == "rationale" {
			rationale = k
		}
	}
	if rationale != "cart/cart.go#L26" || !strings.HasPrefix(g.nodes[rationale].Name, "NOTE: a nil map read is safe") {
		t.Fatalf("rationale node %q %+v", rationale, g.nodes[rationale])
	}
	if _, ok := g.edges[rationale+" -rationale_for-> cart::memStore.Get"]; !ok {
		t.Error("rationale not linked to memStore.Get")
	}
}

// TestExtractShopMeetsIngestContract: every edge's source is a node of the
// file it is listed under and its target exists, so the server resolves
// every edge; output is sorted and identical across runs.
func TestExtractShopMeetsIngestContract(t *testing.T) {
	g := extractShop(t)
	for _, f := range g.files {
		own := map[string]bool{}
		for _, n := range f.Nodes {
			own[n.Key] = true
		}
		for _, e := range f.Edges {
			if !own[e.Src] {
				t.Errorf("%s: edge source %s is not a node of the file", f.Path, e.Src)
			}
			if _, ok := g.nodes[e.Dst]; !ok {
				t.Errorf("%s: edge target %s does not exist", f.Path, e.Dst)
			}
		}
		if !slices.IsSortedFunc(f.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) }) {
			t.Errorf("%s: nodes not sorted", f.Path)
		}
	}
	first, _ := json.Marshal(g.files)
	again, _ := json.Marshal(extractShop(t).files)
	if string(first) != string(again) {
		t.Fatal("two extractions of the same tree differ")
	}
}

func TestExtractHonoursInclude(t *testing.T) {
	files, _, err := Extractor{}.Extract(context.Background(), extract.Options{Root: "testdata/shop",
		Include: func(rel string) bool { return !strings.HasPrefix(rel, "api/") }})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasPrefix(f.Path, "api/") {
			t.Fatalf("excluded file %s extracted", f.Path)
		}
	}
}

func TestGuessName(t *testing.T) {
	for in, want := range map[string]string{
		"net/http": "http", "github.com/jackc/pgx/v5": "pgx", "gopkg.in/yaml.v3": "yaml",
		"github.com/go-git/go-git/v5": "git", "github.com/a/b-c": "b_c",
	} {
		if got := guessName(in); got != want {
			t.Errorf("guessName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExtractShopFields(t *testing.T) {
	g := extractShop(t)
	for key, file := range map[string]string{
		"cart::Item.ID":        "cart/cart.go",
		"cart::Item.Name":      "cart/cart.go",
		"cart::memStore.items": "cart/cart.go",
		"api::Server.store":    "api/api.go",
	} {
		n, ok := g.nodes[key]
		if !ok || n.Kind != "field" || g.nodeFile[key] != file {
			t.Errorf("field %s: %+v in %s", key, n, g.nodeFile[key])
		}
	}
	if n := g.nodes["cart::memStore.items"]; n.Signature != "items map[string]Item" || n.QualifiedName != "cart.memStore.items" {
		t.Errorf("memStore.items: %+v", n)
	}
	// An embedded field is an embeds edge, not a field.
	if _, ok := g.nodes["api::Server.Handler"]; ok {
		t.Error("embedded field emitted as a field")
	}
	for _, want := range []string{
		"cart::Item -contains-> cart::Item.ID",
		"cart/cart.go -contains-> cart::Item.ID",
		"api::Server.store -references-> cart::Store",
		// Selectors, across packages, and composite literal keys.
		"cart::memStore.Get -references-> cart::memStore.items",
		"api::Server.Lookup -references-> api::Server.store",
		"api::Server.Lookup -references-> cart::Item.Name",
		"api::NewServer -references-> api::Server.store",
	} {
		if e, ok := g.edges[want]; !ok || e.Provenance != codegraph.ProvenanceExtracted {
			t.Errorf("missing extracted edge %s", want)
		}
	}
}

// Generated files (a "Code generated ... DO NOT EDIT." comment) mark their
// nodes, so analytics can tell sqlc or protoc output from code people edit.
func TestExtractMarksGeneratedFiles(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"go.mod":   "module example.com/gen\n\ngo 1.24\n",
		"gen.go":   "// Code generated by sqlc. DO NOT EDIT.\n\npackage gen\n\nfunc Query() {}\n",
		"plain.go": "package gen\n\n// Code generated by hand is not generated code.\nfunc Hand() { Query() }\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files, _, err := Extractor{}.Extract(context.Background(), extract.Options{Root: dir})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	for _, f := range files {
		for _, n := range f.Nodes {
			got[n.Key] = n.Attrs["generated"]
		}
	}
	if got["gen.go"] != true || got[".::Query"] != true || got["plain.go"] != nil || got[".::Hand"] != nil {
		t.Fatalf("generated attrs: %v", got)
	}
}
