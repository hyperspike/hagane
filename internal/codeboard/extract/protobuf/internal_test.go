package protobuf

import (
	"slices"
	"testing"
)

func TestBufRoots(t *testing.T) {
	for _, c := range []struct {
		rel, src string
		want     []string
	}{
		{"buf.yaml", "version: v2\nmodules:\n  - path: proto\n    excludes:\n      - proto/x\n  - path: \"api\" # comment\n", []string{"api", "proto"}},
		{"buf.yaml", "version: v2\nmodules:\n- path: proto\n", []string{"proto"}},
		{"sub/buf.yaml", "version: v2\nlint:\n  use: [STANDARD]\n", []string{"sub"}},
		{"sub/buf.yaml", "version: v1\nbuild:\n  roots:\n    - a\n    - b\n", []string{"sub/a", "sub/b"}},
		{"sub/buf.yaml", "version: v1\nbuild:\n  roots: [a, 'b']\n", []string{"sub/a", "sub/b"}},
		{"buf.yaml", "version: v1\nbreaking:\n  use:\n    - FILE\n", []string{"."}},
		{"buf.work.yaml", "version: v1\ndirectories:\n  - proto\n  - vendor/x\n", []string{"proto", "vendor/x"}},
		{"buf.work.yaml", "version: v1\ndirectories: [a]\n", []string{"a"}},
		{"buf.yaml", "modules:\n  - path: ../outside\n", []string{"."}},
	} {
		if got := bufRoots(c.rel, []byte(c.src)); !slices.Equal(got, c.want) {
			t.Errorf("bufRoots(%s, %q) = %v, want %v", c.rel, c.src, got, c.want)
		}
	}
}

func TestCommentText(t *testing.T) {
	for raw, want := range map[string]string{
		"// Hello.":                   "Hello.",
		"//  indented":                " indented",
		"/* One. */":                  "One.",
		"/**\n * Two\n * lines.\n */": "Two\nlines.",
		"/*\n   bare\n   block\n*/":   "bare\nblock",
	} {
		if got := commentText(raw); got != want {
			t.Errorf("commentText(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestMalformedNeverPanics(t *testing.T) {
	for _, src := range []string{
		"", "message", "message {", "service S { rpc ( returns", "enum E { A = ; }", "extend { int32 x = 1; }",
		"syntax = \"proto3\"; message M { map<string, > m = 1; oneof { } }", "import ;", "package ;",
		"message M { message M { message M {", "\x00\xff", "edition = \"2023\"; message M { group G = 1 {} }",
	} {
		f, _ := parseFile("x.proto", []byte(src))
		if f != nil {
			f.finish()
		}
	}
}
