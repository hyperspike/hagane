package markdown_test

import (
	"context"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/markdown"
)

// withGo runs the Go and Markdown extractors together, as a client does, so
// documents link to Go symbols.
type withGo struct{}

func (withGo) Name() string { return "go+markdown" }

func (withGo) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	res, err := extract.Extract(ctx, opts, golang.Extractor{}, markdown.Extractor{})
	if err != nil {
		return nil, nil, err
	}
	return res.Files, res.Warnings, nil
}

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
	amb = codegraph.ProvenanceAmbiguous
)

func TestDocumentsLinkToCode(t *testing.T) {
	g := extracttest.Run(t, withGo{}, "testdata/repo")
	if len(g.Warnings) != 0 {
		t.Fatalf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"README.md":                      "file",
		"README.md::shop":                "section",
		"README.md::usage":               "section",
		"README.md::usage-1":             "section", // a repeated heading
		"docs/guide.md::install-steps":   "section",
		"docs/guide.md::install-steps-1": "section",
		// Link targets no extractor handles get bare file nodes.
		"img/logo.png":     "file",
		"scripts/build.sh": "file",
	})
	g.WantEdges(t, map[string]string{
		"README.md -contains-> README.md::shop":           ex,
		"README.md::shop -contains-> README.md::usage":    ex,
		"README.md::usage -contains-> README.md::usage-1": ex,
		// Links: files, sections, line anchors, the root, the same file.
		"README.md::usage -references-> pkg/cart/cart.go":                 ex,
		"README.md::usage -references-> pkg/cart::Cart.Add":               ex, // #L7 and #L7-L9
		"README.md::usage -references-> docs/guide.md::install-steps":     ex,
		"README.md::usage -references-> README.md::shop":                  ex,
		"README.md::usage -references-> img/logo.png":                     ex,
		"README.md::usage -references-> scripts/build.sh":                 ex,
		"docs/guide.md::install-steps-1 -references-> README.md::usage-1": ex,
		"docs/guide.md::install-steps-1 -references-> pkg/cart/cart.go":   ex, // root-relative
		// Code spans: a unique qualified-name suffix, a path, a package.
		"README.md::shop -references-> pkg/cart::Cart":      inf,
		"README.md::usage -references-> pkg/cart":           ex,
		"README.md::usage -references-> pkg/x/util::Helper": amb,
		"README.md::usage -references-> pkg/y/util::Helper": amb,
	})
	g.NoEdges(t,
		"README.md::usage -references-> pkg/cart::Total", // bare identifiers and fenced code
		"README.md::shop -references-> pkg/cart::Total",
	)
	for _, k := range []string{"nope.md", "outside.md", "../outside.md", "Not a heading"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
	if _, ok := g.Nodes["README.md::not-a-heading"]; ok {
		t.Error("front matter parsed as a heading")
	}

	usage := g.Nodes["README.md::usage"]
	if usage.QualifiedName != "Shop › Usage" || usage.StartLine != 10 || usage.EndLine != 27 {
		t.Errorf("usage section: %+v", usage)
	}
	// The summary is the section's first paragraph, after the list.
	if want := "Call Cart.Add() or pkg/cart/cart.go, see the cart and Add or the range. Total alone is too common, util.Helper is ambiguous, pkg/cart is the package."; usage.Summary != want {
		t.Errorf("usage summary %q, want %q", usage.Summary, want)
	}
	if s := g.Nodes["README.md"].Summary; s != "The shop keeps a cart.Cart per session." {
		t.Errorf("file summary %q", s)
	}
	if n := g.Nodes["docs/guide.md::install-steps"]; n.StartLine != 3 || n.EndLine != 6 {
		t.Errorf("install-steps lines %d-%d, want 3-6", n.StartLine, n.EndLine)
	}
	if e := g.Edges["README.md::usage -references-> img/logo.png"]; e.Line != 18 {
		t.Errorf("image link on line %d, want 18", e.Line)
	}
}

// Alone, the Markdown extractor still links documents to each other and to
// files.
func TestMarkdownAlone(t *testing.T) {
	g := extracttest.Run(t, markdown.Extractor{}, "testdata/repo")
	g.WantEdges(t, map[string]string{
		"docs/guide.md::install-steps-1 -references-> README.md::usage-1": ex,
		"README.md::usage -references-> pkg/cart/cart.go":                 ex,
	})
	g.NoEdges(t, "README.md::shop -references-> pkg/cart::Cart")
}

func TestIncludeLimitsLinkTargets(t *testing.T) {
	opts := extract.Options{Root: "testdata/repo", Include: func(rel string) bool { return rel != "scripts/build.sh" }}
	res, err := extract.Extract(context.Background(), opts, markdown.Extractor{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Files {
		if f.Path == "scripts/build.sh" {
			t.Fatal("an excluded file got a bare node")
		}
	}
}

// Documents mention environment variables that code reads; a mention alone
// creates no variable.
func TestDocumentsMentionEnvironment(t *testing.T) {
	g := extracttest.Run(t, withGo{}, "testdata/envrepo")
	g.WantEdges(t, map[string]string{
		"cmd/shop::main -references-> env:SHOP_URL":           ex,
		"README.md::configuration -references-> env:SHOP_URL": inf,
	})
	if e := g.Edges["README.md::configuration -references-> env:SHOP_URL"]; e.Line != 5 {
		t.Errorf("mention on line %d, want 5 (the first)", e.Line)
	}
	for _, k := range []string{"env:SHOP_UNUSED", "env:MAX"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
}

// Agent memory files import the files their @path mentions name, as Claude
// Code expands them (recursively, so an AGENTS.md that CLAUDE.md imports
// expands its own) and Gemini CLI expands GEMINI.md's; code, e-mail
// addresses, home and absolute paths and other documents' mentions are not
// imports.
func TestClaudeMemoryImports(t *testing.T) {
	g := extracttest.Run(t, markdown.Extractor{}, "testdata/claude")
	g.WantEdges(t, map[string]string{
		"CLAUDE.md -imports-> AGENTS.md":            ex,
		"CLAUDE.md -imports-> docs/design_notes.md": ex, // underscores split goldmark text
		"CLAUDE.md -imports-> sub/CLAUDE.md":        ex, // trailing full stop dropped
		"CLAUDE.md -imports-> docs/style.md":        ex, // in a list
		"sub/CLAUDE.md -imports-> AGENTS.md":        ex, // relative to the file
		"AGENTS.md -imports-> docs/style.md":        ex,
		"GEMINI.md -imports-> docs/style.md":        ex,
	})
	g.NoEdges(t,
		"CLAUDE.md -imports-> docs/hidden.md",
		"CLAUDE.md -imports-> docs/fenced.md",
	)
	for k := range g.Edges {
		if strings.Contains(k, "-imports->") && (strings.Contains(k, "example.com") || strings.Contains(k, "nope.md") || strings.Contains(k, "me.md") || strings.Contains(k, "etc/")) {
			t.Errorf("unexpected import %s", k)
		}
	}
	if e := g.Edges["CLAUDE.md -imports-> docs/design_notes.md"]; e.Line != 5 {
		t.Errorf("import on line %d, want 5", e.Line)
	}
}
