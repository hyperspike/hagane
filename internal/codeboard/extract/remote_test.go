package extract

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

func remoteFile(path string, attrs map[string]any, nodes [][2]string, edges ...codegraph.Edge) codegraph.File {
	f := codegraph.File{Path: path, Nodes: []codegraph.Node{{Key: path, Kind: "file", Attrs: attrs}}, Edges: edges}
	for _, n := range nodes {
		f.Nodes = append(f.Nodes, codegraph.Node{Key: n[0], Kind: n[1]})
	}
	return f
}

func ed(src, dst, kind string, conf int) codegraph.Edge {
	return codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: "extracted", Confidence: conf}
}

func remoteCalls(files []codegraph.File) []string {
	var out []string
	for _, f := range files {
		for _, e := range f.Edges {
			if e.Kind == "calls" && e.Provenance == "inferred" && !strings.HasPrefix(e.Dst, "route:") && !strings.HasPrefix(e.Dst, "op:") {
				out = append(out, e.Src+" -> "+e.Dst)
			}
		}
	}
	slices.Sort(out)
	return out
}

func TestLinkRemote(t *testing.T) {
	gen := map[string]any{"generated": true}
	test := map[string]any{"test": true}
	files := []codegraph.File{
		remoteFile("api.proto", nil, [][2]string{{"rpc:Get", "rpc"}, {"rpc:List", "rpc"}, {"rpc:Many", "rpc"}}),
		// Generated stubs: the client interface refers to the rpc, the
		// server interface implements it.
		remoteFile("gen.go", gen, [][2]string{{"gen:Client.Get", "method"}, {"gen:Server.Get", "method"}, {"route:twirp", "route"}},
			ed("gen:Client.Get", "rpc:Get", "references", 100),
			ed("gen:Server.Get", "rpc:Get", "implements", 100),
			ed("route:twirp", "rpc:List", "implements", 100)),
		remoteFile("server.go", nil, [][2]string{{"srv:Get", "method"}, {"srv:List", "method"}},
			ed("srv:Get", "rpc:Get", "implements", 100),
			ed("srv:List", "rpc:List", "implements", 80)),
		remoteFile("fake_test.go", test, [][2]string{{"fake:Get", "method"}},
			ed("fake:Get", "rpc:Get", "implements", 100)),
		remoteFile("many.go", nil, [][2]string{{"m1", "method"}, {"m2", "method"}, {"m3", "method"}, {"m4", "method"}, {"m5", "method"},
			{"m6", "method"}, {"m7", "method"}, {"m8", "method"}, {"m9", "method"}},
			ed("m1", "rpc:Many", "implements", 50), ed("m2", "rpc:Many", "implements", 50), ed("m3", "rpc:Many", "implements", 50),
			ed("m4", "rpc:Many", "implements", 50), ed("m5", "rpc:Many", "implements", 50), ed("m6", "rpc:Many", "implements", 50),
			ed("m7", "rpc:Many", "implements", 50), ed("m8", "rpc:Many", "implements", 50), ed("m9", "rpc:Many", "implements", 50)),
		remoteFile("client.go", nil, [][2]string{{"cli:Get", "function"}, {"cli:Many", "function"}, {"cli:const", "constant"}},
			ed("cli:Get", "gen:Client.Get", "calls", 100),
			ed("cli:Many", "rpc:Many", "calls", 50),
			ed("cli:const", "rpc:Get", "references", 100)),
		remoteFile("web.ts", nil, [][2]string{{"web:list", "function"}, {"web:find", "function"}},
			codegraph.Edge{Src: "web:list", Dst: "route:twirp", Kind: "calls", Provenance: "inferred", Confidence: 60},
			codegraph.Edge{Src: "web:find", Dst: "op:find", Kind: "calls", Provenance: "inferred", Confidence: 60}),
		// An OpenAPI operation served by a route whose handler is a method.
		remoteFile("openapi.yaml", nil, [][2]string{{"op:find", "operation"}}),
		remoteFile("routes.go", nil, [][2]string{{"route:find", "route"}, {"h:find", "function"}},
			ed("route:find", "op:find", "implements", 70),
			ed("route:find", "h:find", "references", 100)),
	}
	got := remoteCalls(LinkRemote(files))
	want := []string{"cli:Get -> srv:Get", "web:find -> h:find", "web:list -> srv:List"}
	if !slices.Equal(got, want) {
		t.Fatalf("remote calls = %q, want %q", got, want)
	}
	for _, f := range files {
		for _, e := range f.Edges {
			if e.Src == "web:list" && e.Dst == "srv:List" && (e.Confidence != 60 || f.Path != "web.ts") {
				t.Errorf("web:list -> srv:List = %+v in %s, want confidence 60 in web.ts", e, f.Path)
			}
		}
	}
}

// A test calling the API only has a fake server: the fake handles it.
func TestLinkRemoteFakeServer(t *testing.T) {
	files := []codegraph.File{
		remoteFile("api.proto", nil, [][2]string{{"rpc:Get", "rpc"}}),
		remoteFile("x_test.go", map[string]any{"test": true}, [][2]string{{"fake:Get", "method"}, {"TestGet", "test"}},
			ed("fake:Get", "rpc:Get", "implements", 100),
			ed("TestGet", "rpc:Get", "calls", 100)),
	}
	if got := remoteCalls(LinkRemote(files)); !slices.Equal(got, []string{"TestGet -> fake:Get"}) {
		t.Fatalf("remote calls = %q", got)
	}
}

// Examples each serving the same rpc: a client reaches its own server;
// equally near servers are ambiguous.
func TestLinkRemoteNearest(t *testing.T) {
	files := []codegraph.File{
		remoteFile("api.proto", nil, [][2]string{{"rpc:Echo", "rpc"}}),
		remoteFile("examples/tls/server.rs", nil, [][2]string{{"tls:echo", "method"}}, ed("tls:echo", "rpc:Echo", "implements", 50)),
		remoteFile("examples/auth/server.rs", nil, [][2]string{{"auth:echo", "method"}}, ed("auth:echo", "rpc:Echo", "implements", 50)),
		remoteFile("examples/tls/client.rs", nil, [][2]string{{"tls:main", "function"}}, ed("tls:main", "rpc:Echo", "calls", 50)),
		remoteFile("tools/probe.rs", nil, [][2]string{{"probe", "function"}}, ed("probe", "rpc:Echo", "calls", 50)),
	}
	got := map[string]string{}
	for _, f := range LinkRemote(files) {
		for _, e := range f.Edges {
			if e.Kind == "calls" && e.Provenance != "extracted" {
				got[e.Src+" -> "+e.Dst] = e.Provenance
			}
		}
	}
	want := map[string]string{
		"tls:main -> tls:echo": codegraph.ProvenanceInferred,
		"probe -> tls:echo":    codegraph.ProvenanceAmbiguous,
		"probe -> auth:echo":   codegraph.ProvenanceAmbiguous,
	}
	if len(got) != len(want) {
		t.Fatalf("remote calls = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}
