package codegraph

import (
	"errors"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
)

const sha = "0123456789abcdef0123456789abcdef01234567"

func validInput() IngestInput {
	return IngestInput{
		Scope: "acme/app", Repo: "app", Ref: "main", Commit: sha, Full: true, Extractor: "codeboard/1",
		Files: []File{{
			Path: "cmd/main.go", Language: "go",
			Nodes: []Node{
				{Key: "cmd/main.go", Kind: "file", Name: "main.go"},
				{Key: "cmd/main.go::main", Kind: "function", Name: "main", StartLine: 3, EndLine: 9},
			},
			Edges: []Edge{
				{Src: "cmd/main.go", Dst: "cmd/main.go::main", Kind: "contains", Provenance: ProvenanceExtracted, Confidence: 100},
				{Src: "cmd/main.go::main", Dst: "lib/x.go::Run", Kind: "calls", Provenance: ProvenanceInferred, Confidence: 80, Line: 5},
			},
		}},
	}
}

func TestValidateAcceptsWellFormedInput(t *testing.T) {
	v, err := validate(validInput())
	if err != nil {
		t.Fatal(err)
	}
	if v.nodes != 2 || v.edges != 2 || v.redacted != 0 {
		t.Fatalf("nodes=%d edges=%d redacted=%d", v.nodes, v.edges, v.redacted)
	}
	if v.attrs["cmd/main.go::main"] != "{}" {
		t.Fatalf("attrs = %q", v.attrs["cmd/main.go::main"])
	}
}

func TestValidateRejects(t *testing.T) {
	for name, mutate := range map[string]func(*IngestInput){
		"repo with slash":      func(in *IngestInput) { in.Repo = "a/b" },
		"empty ref":            func(in *IngestInput) { in.Ref = "" },
		"qualified ref":        func(in *IngestInput) { in.Ref = "refs/heads/main" },
		"ref with newline":     func(in *IngestInput) { in.Ref = "main\nx" },
		"short commit":         func(in *IngestInput) { in.Commit = "abc123" },
		"uppercase commit":     func(in *IngestInput) { in.Commit = strings.ToUpper(sha) },
		"bad base":             func(in *IngestInput) { in.BaseCommit = "HEAD" },
		"no extractor":         func(in *IngestInput) { in.Extractor = "" },
		"full with removals":   func(in *IngestInput) { in.Removed = []string{"old.go"} },
		"absolute path":        func(in *IngestInput) { in.Files[0].Path = "/etc/passwd" },
		"parent path":          func(in *IngestInput) { in.Files[0].Path = "../x.go" },
		"unclean path":         func(in *IngestInput) { in.Files[0].Path = "cmd/../cmd/main.go" },
		"backslash path":       func(in *IngestInput) { in.Files[0].Path = `cmd\main.go` },
		"dot path":             func(in *IngestInput) { in.Files[0].Path = "." },
		"duplicate path":       func(in *IngestInput) { in.Files = append(in.Files, File{Path: "cmd/main.go"}) },
		"removed and changed":  func(in *IngestInput) { in.Full = false; in.Removed = []string{"cmd/main.go"} },
		"bad language":         func(in *IngestInput) { in.Files[0].Language = "Go Lang" },
		"empty key":            func(in *IngestInput) { in.Files[0].Nodes[0].Key = "" },
		"bad node kind":        func(in *IngestInput) { in.Files[0].Nodes[0].Kind = "Function" },
		"nameless node":        func(in *IngestInput) { in.Files[0].Nodes[0].Name = "" },
		"inverted lines":       func(in *IngestInput) { in.Files[0].Nodes[1].EndLine = 1 },
		"end without start":    func(in *IngestInput) { in.Files[0].Nodes[1].StartLine = 0 },
		"duplicate key":        func(in *IngestInput) { in.Files[0].Nodes[1].Key = "cmd/main.go" },
		"foreign edge source":  func(in *IngestInput) { in.Files[0].Edges[1].Src = "lib/x.go::Run" },
		"edge without target":  func(in *IngestInput) { in.Files[0].Edges[1].Dst = "" },
		"bad edge kind":        func(in *IngestInput) { in.Files[0].Edges[1].Kind = "CALLS" },
		"server-computed kind": func(in *IngestInput) { in.Files[0].Edges[1].Kind = SimilarKind },
		"uppercase provenance": func(in *IngestInput) { in.Files[0].Edges[1].Provenance = "EXTRACTED" },
		"confidence above 100": func(in *IngestInput) { in.Files[0].Edges[1].Confidence = 101 },
		"negative confidence":  func(in *IngestInput) { in.Files[0].Edges[1].Confidence = -1 },
		"negative line":        func(in *IngestInput) { in.Files[0].Edges[1].Line = -1 },
		"key defined in two files": func(in *IngestInput) {
			in.Files = append(in.Files, File{Path: "b.go", Nodes: []Node{{Key: "cmd/main.go::main", Kind: "function", Name: "main"}}})
		},
		"oversized attrs": func(in *IngestInput) {
			in.Files[0].Nodes[1].Attrs = map[string]any{"x": strings.Repeat("a", maxAttrsLen)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := validInput()
			mutate(&in)
			_, err := validate(in)
			var ve *memory.ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("got %v, want a validation error", err)
			}
		})
	}
}

func TestValidateRedactsSecretsAndKeepsNode(t *testing.T) {
	in := validInput()
	in.Files[0].Nodes[1].Summary = "Calls the API with token ghp_1234567890abcdefghijklmnopqrstuvwxyz12 for now."
	in.Files[0].Nodes[1].Signature = "func main()"
	in.Files[0].Nodes[1].Attrs = map[string]any{"default": "AKIAIOSFODNN7EXAMPLF"}
	v, err := validate(in)
	if err != nil {
		t.Fatal(err)
	}
	n := v.Files[0].Nodes[1]
	if n.Summary != "" || v.attrs[n.Key] != "{}" {
		t.Fatalf("secret-bearing fields kept: summary=%q attrs=%q", n.Summary, v.attrs[n.Key])
	}
	if n.Signature != "func main()" {
		t.Fatalf("clean signature dropped: %q", n.Signature)
	}
	if v.redacted != 2 {
		t.Fatalf("redacted = %d, want 2", v.redacted)
	}
	// The caller's input is not modified.
	if in.Files[0].Nodes[1].Summary == "" {
		t.Fatal("validate modified the caller's input")
	}
}

func TestValidateTruncatesLongTextOnRuneBoundary(t *testing.T) {
	in := validInput()
	in.Files[0].Nodes[1].Summary = strings.Repeat("é", maxSummaryLen) // 2 bytes each
	v, err := validate(in)
	if err != nil {
		t.Fatal(err)
	}
	s := v.Files[0].Nodes[1].Summary
	if len(s) > maxSummaryLen || !strings.HasSuffix(s, "é") {
		t.Fatalf("truncated to %d bytes, valid ending %v", len(s), strings.HasSuffix(s, "é"))
	}
}

// A generated or test file's mark reaches its declarations, not packages.
func TestValidateInheritsFileMarks(t *testing.T) {
	in := validInput()
	f := &in.Files[0]
	f.Nodes[0].Attrs = map[string]any{"generated": true, "test": true}
	f.Nodes = append(f.Nodes, Node{Key: "cmd", Kind: "package", Name: "main"},
		Node{Key: "cmd/main.go::T", Kind: "type", Name: "T", StartLine: 1, EndLine: 2, Attrs: map[string]any{"test": false}})
	v, err := validate(in)
	if err != nil {
		t.Fatal(err)
	}
	if got := v.attrs["cmd/main.go::main"]; got != `{"generated":true,"test":true}` {
		t.Errorf("main attrs = %s", got)
	}
	if got := v.attrs["cmd/main.go::T"]; got != `{"generated":true,"test":false}` {
		t.Errorf("T attrs = %s, want its own test mark kept", got)
	}
	if got := v.attrs["cmd"]; got != "{}" {
		t.Errorf("package attrs = %s", got)
	}
	if in.Files[0].Nodes[1].Attrs != nil {
		t.Errorf("caller's input modified: %v", in.Files[0].Nodes[1].Attrs)
	}
}
