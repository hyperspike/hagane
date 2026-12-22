package extract

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

func TestDependencyLinks(t *testing.T) {
	file := func(p string, keys ...string) codegraph.File {
		f := codegraph.File{Path: p, Nodes: []codegraph.Node{{Key: p, Kind: "file", Name: p}}}
		for _, k := range keys {
			f.Nodes = append(f.Nodes, codegraph.Node{Key: k, Kind: "module", Name: k})
		}
		return f
	}
	files := []codegraph.File{file("go.mod", "go.mod::m"), file("main.go"), file("a.csproj", "a.csproj::A")}
	var refs []Ref
	// Many manifests with long paths: the attrs must stay under the limit.
	for i := range 200 {
		p := strings.Repeat("d", 200) + "/" + string(rune('a'+i%26)) + strings.Repeat("x", i) + "/go.mod"
		files = append(files, file(p, p+"::m"))
		refs = append(refs, Ref{Src: p + "::m", Kind: "imports", Line: 3, Dep: &Dependency{Ecosystem: EcoGo, Name: "github.com/a/b", Manifest: p, Version: "v1.0.0"}})
	}
	refs = append(refs,
		Ref{Src: "go.mod::m", Kind: "imports", Line: 4, Dep: &Dependency{Ecosystem: EcoGo, Name: "github.com/a/b", Manifest: "go.mod", Version: "v1.0.0", Locked: "v1.0.0"}},
		Ref{Src: "go.mod::m", Kind: "imports", Line: 5, Dep: &Dependency{Ecosystem: EcoGo, Name: "github.com/a/b/v2", Manifest: "go.mod", Version: "v2.1.0", Scope: ScopeIndirect}},
		Ref{Src: "main.go", Kind: "imports", Line: 1, Dependency: "go:github.com/a/b/v2/pkg/x"},
		Ref{Src: "main.go", Kind: "imports", Line: 2, Dependency: "go:github.com/a/bc"},                     // not on a / boundary
		Ref{Src: "main.go", Kind: "imports", Line: 3, Dependency: "go:github.com/other/x"},                  // undeclared
		Ref{Src: "main.go", Kind: "imports", Line: 4, Dep: &Dependency{Ecosystem: EcoGo, Name: "bad name"}}, // invalid
		Ref{Src: "a.csproj::A", Kind: "imports", Line: 2, Dep: &Dependency{Ecosystem: EcoNuGet, Name: "newtonsoft.json", Manifest: "a.csproj"}},
		Ref{Dep: &Dependency{Ecosystem: EcoNuGet, Name: "Newtonsoft.Json", Locked: "13.0.3", Checksum: "abc"}},
		Ref{Kind: "imports", Dep: &Dependency{Ecosystem: EcoNuGet, Name: "System.Memory", From: "NEWTONSOFT.JSON"}},
	)
	out := Link(Options{}, files, refs)
	var deps codegraph.File
	edges := map[string]bool{}
	for _, f := range out {
		if f.Path == DependencyPath {
			deps = f
		}
		for _, e := range f.Edges {
			edges[e.Src+" -"+e.Kind+"-> "+e.Dst] = true
		}
	}
	keys := map[string]codegraph.Node{}
	for _, n := range deps.Nodes {
		keys[n.Key] = n
	}
	if len(keys) != 4 {
		t.Fatalf("dependency nodes %v", keys)
	}
	for _, e := range []string{
		"go.mod::m -imports-> dep:go:github.com/a/b",
		"main.go -imports-> dep:go:github.com/a/b/v2",
		"a.csproj::A -imports-> dep:nuget:Newtonsoft.Json",
		"dep:nuget:Newtonsoft.Json -imports-> dep:nuget:System.Memory",
	} {
		if !edges[e] {
			t.Errorf("missing %s in %v", e, edges)
		}
	}
	for e := range edges {
		if strings.Contains(e, "a/bc") || strings.Contains(e, "other") || strings.Contains(e, "bad") {
			t.Errorf("unexpected %s", e)
		}
	}
	b, _ := json.Marshal(keys["dep:go:github.com/a/b"].Attrs)
	if len(b) > maxDepAttrs || !strings.Contains(string(b), `"declared_more"`) {
		t.Errorf("attrs of a dependency with 201 manifests: %d bytes", len(b))
	}
	if a := keys["dep:go:github.com/a/b/v2"].Attrs; a["direct"] != false {
		t.Errorf("an indirect require is not direct: %v", a)
	}
	if n := keys["dep:nuget:Newtonsoft.Json"]; n.Signature != "Newtonsoft.Json 13.0.3" || n.Attrs["direct"] != true {
		t.Errorf("Newtonsoft.Json %+v", n)
	}
	if err := codegraph.Validate(codegraph.IngestInput{Repo: "r", Ref: "main", Commit: strings.Repeat("a", 40), Extractor: "codeboard/1", Full: true, Files: out}); err != nil {
		t.Fatal(err)
	}
}
