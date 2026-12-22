package extract

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

func TestEnvMention(t *testing.T) {
	for span, want := range map[string]string{
		"CODEBOARD_TOKEN":           "CODEBOARD_TOKEN",
		"$CODEBOARD_TOKEN":          "CODEBOARD_TOKEN",
		"${CODEBOARD_TOKEN}":        "CODEBOARD_TOKEN",
		"CODEBOARD_PROVIDER=onnx":   "CODEBOARD_PROVIDER",
		" TEST_DATABASE_URL ":       "TEST_DATABASE_URL",
		"MAX":                       "", // no underscore: a word or a constant
		"codeboard_token":           "", // lower case
		"CODEBOARD_":                "", // a prefix
		"_PRIVATE":                  "",
		"extract.Extractor":         "",
		"CODEBOARD_TOKEN and more":  "",
		"=CODEBOARD_TOKEN":          "",
		"${CODEBOARD_TOKEN:-x}":     "",
		"CODEBOARD_A_B_C_D_E_F_G_H": "CODEBOARD_A_B_C_D_E_F_G_H",
	} {
		got, ok := EnvMention(span)
		if got != want || ok != (want != "") {
			t.Errorf("EnvMention(%q) = %q, %v; want %q", span, got, ok, want)
		}
	}
	for name, want := range map[string]bool{"HOME": true, "http_proxy": true, "_X": true, "1X": false, "A-B": false, "": false} {
		if EnvName(name) != want {
			t.Errorf("EnvName(%q) = %v", name, !want)
		}
	}
}

func TestLinkEnv(t *testing.T) {
	files := []codegraph.File{
		{Path: "main.go", Nodes: []codegraph.Node{{Key: "main.go", Kind: "file", Name: "main.go"}, {Key: "p::run", Kind: "function", Name: "run"}},
			Edges: []codegraph.Edge{
				{Src: "p::run", Dst: EnvKey("APP_URL"), Kind: EnvReads, Provenance: "extracted", Confidence: 100},
				{Src: "p::run", Dst: EnvKey("APP_CHILD"), Kind: EnvSets, Provenance: "extracted", Confidence: 100},
				{Src: "p::run", Dst: EnvKey("not-a-name"), Kind: EnvReads, Provenance: "extracted", Confidence: 100},
			}},
		{Path: "README.md", Nodes: []codegraph.Node{{Key: "README.md", Kind: "file", Name: "README.md"}}},
	}
	refs := []Ref{
		{Src: "README.md", Kind: "references", Line: 3, Env: "APP_URL"},
		{Src: "README.md", Kind: "references", Line: 4, Env: "APP_UNREAD"}, // no code reads it: no node, no edge
	}
	out := Link(Options{}, files, refs)
	if len(out) != 3 || out[0].Path != EnvPath {
		t.Fatalf("files: %+v", out)
	}
	var names []string
	for _, n := range out[0].Nodes {
		if n.Kind != EnvKind || n.Key != EnvKey(n.Name) || n.QualifiedName != n.Name {
			t.Errorf("env node %+v", n)
		}
		names = append(names, n.Name)
	}
	if len(names) != 2 || names[0] != "APP_CHILD" || names[1] != "APP_URL" {
		t.Errorf("env nodes %v", names)
	}
	readme := out[1]
	if readme.Path != "README.md" || len(readme.Edges) != 1 || readme.Edges[0].Dst != EnvKey("APP_URL") ||
		readme.Edges[0].Provenance != codegraph.ProvenanceInferred || readme.Edges[0].Confidence != linkUnique {
		t.Errorf("README edges %+v", readme.Edges)
	}
	in := codegraph.IngestInput{Repo: "r", Ref: "main", Commit: "0123456789abcdef0123456789abcdef01234567", Full: true,
		Extractor: Version, Files: out}
	if err := codegraph.Validate(in); err != nil {
		t.Errorf("server would reject the extraction: %v", err)
	}

	// No edges to variables: no file.
	if out := Link(Options{}, files[1:], nil); len(out) != 1 {
		t.Errorf("files without variables: %+v", out)
	}
	// A corpus file at EnvPath (impossible from the extractors) is never
	// replaced.
	taken := append([]codegraph.File{{Path: EnvPath, Nodes: []codegraph.Node{{Key: EnvPath, Kind: "file", Name: "env"}}}}, files...)
	if out := Link(Options{}, taken, nil); len(out) != 3 || out[0].Nodes[0].Kind != "file" {
		t.Errorf("existing %s: %+v", EnvPath, out[0])
	}
}
