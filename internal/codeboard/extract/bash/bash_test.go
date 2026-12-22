package bash

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

const ex = codegraph.ProvenanceExtracted

func TestBash(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"scripts/release.sh::build_image":  "function",
		"scripts/release.sh::main":         "function",
		"scripts/lib.sh::log":              "function",
		"scripts/deeper.sh::shared_helper": "function",
		"bin/run-tests":                    "file", // extensionless, with a shebang
		"tests/smoke_test.sh::run":         "function",
	})
	if _, ok := g.Nodes["bin/notes"]; ok {
		t.Error("extensionless file without a shebang extracted")
	}
	if n := g.Nodes["scripts/release.sh::build_image"]; n.Summary != "Builds the image for a tag." || n.Signature != "build_image()" {
		t.Errorf("build_image: %+v", n)
	}
	if n := g.Nodes["scripts/release.sh"]; n.Summary != "Builds and publishes a release." {
		t.Errorf("file summary %q", n.Summary)
	}
	if g.Nodes["tests/smoke_test.sh"].Attrs["test"] != true {
		t.Error("test script not marked")
	}
	g.WantEdges(t, map[string]string{
		// source through $(cd $(dirname BASH_SOURCE) && pwd), a literal
		// path beside the script, and ${BASH_SOURCE%/*}.
		"scripts/release.sh -imports-> scripts/lib.sh":    ex,
		"scripts/release.sh -imports-> scripts/common.sh": ex,
		"scripts/lib.sh -imports-> scripts/deeper.sh":     ex,
		// Calls: the script's own functions, a sourced file's, and a
		// function sourced transitively.
		"scripts/release.sh::main -calls-> scripts/release.sh::build_image":  ex,
		"scripts/release.sh::build_image -calls-> scripts/lib.sh::log":       ex,
		"scripts/release.sh::main -calls-> scripts/common.sh::publish":       ex,
		"scripts/release.sh::main -calls-> scripts/deeper.sh::shared_helper": ex,
		"scripts/release.sh -calls-> scripts/release.sh::main":               ex,
		// What it runs: $ROOT (git rev-parse --show-toplevel), a script
		// beside it through an interpreter, a Go package, a Dockerfile.
		"scripts/release.sh::main -references-> hack/gen.sh":              ex,
		"scripts/release.sh::main -references-> scripts/tools/check.sh":   ex,
		"scripts/release.sh::build_image -references-> deploy/Dockerfile": ex,
		"bin/run-tests -references-> scripts/release.sh":                  ex,
		// Environment: export and NAME=v cmd write; upper-case names the
		// script never assigns read.
		"scripts/release.sh -configures-> env:VERSION":                     ex,
		"scripts/release.sh::main -configures-> env:APP_MODE":              ex,
		"scripts/release.sh::build_image -references-> env:GITHUB_SHA":     ex,
		"scripts/release.sh::main -references-> env:PUBLISH_TOKEN":         ex,
		"scripts/release.sh#L25 -rationale_for-> scripts/release.sh::main": ex,
	})
	g.NoEdges(t,
		"scripts/release.sh::main -configures-> env:IFS",
		"scripts/release.sh::build_image -references-> env:user",
		"scripts/release.sh::build_image -references-> env:DIR",
	)
}
