package goasm

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
)

const ex = codegraph.ProvenanceExtracted

func TestGoAsm(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", golang.Extractor{}, Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"sum_amd64.s::Sum":    "function",
		"sum_amd64.s::helper": "function",
		"sum_amd64.s::mask":   "variable",
		"sum_arm64.s::Sum":    "function",
	})
	if _, ok := g.Nodes["noasm/x.s"]; ok {
		t.Error("a .s file outside a Go package was extracted")
	}
	sum := g.Nodes["sum_amd64.s::Sum"]
	if sum.Signature != "TEXT ·Sum(SB), NOSPLIT, $0-32" || sum.Summary != "Sum adds xs with SIMD." || sum.EndLine != 13 {
		t.Errorf("Sum: %+v", sum)
	}
	if g.Nodes["sum_amd64.s::helper"].Attrs["static"] != true {
		t.Error("helper<> not static")
	}
	for f, arch := range map[string]string{"sum_amd64.s": "amd64", "sum_arm64.s": "arm64"} {
		if got := g.Nodes[f].Attrs["goarch"]; got != arch {
			t.Errorf("%s goarch %v", f, got)
		}
	}
	g.WantEdges(t, map[string]string{
		// Each architecture's TEXT defines the Go declaration.
		"sum_amd64.s::Sum -defines-> .::Sum": ex,
		"sum_arm64.s::Sum -defines-> .::Sum": ex,
		// Calls: a file-local symbol, a Go function, another corpus
		// package through its import path, a tail call, and BL on arm64
		// to the same file's symbol.
		"sum_amd64.s::Sum -calls-> sum_amd64.s::helper":  ex,
		"sum_amd64.s::Sum -calls-> .::scale":             ex,
		"sum_amd64.s::Sum -calls-> internal/bits::Count": ex,
		"sum_amd64.s::Sum -calls-> sum_amd64.s::tail":    ex,
		"sum_arm64.s::Sum -calls-> sum_arm64.s::tail":    ex,
		"sum_amd64.s::Sum -references-> .::table":        ex,
		"sum_amd64.s -imports-> consts.h":                ex,
	})
	g.NoEdges(t,
		"sum_amd64.s::tail -defines-> .",    // no Go declaration: no edge
		"sum_amd64.s::Sum -calls-> runtime", // outside the corpus
	)
}
