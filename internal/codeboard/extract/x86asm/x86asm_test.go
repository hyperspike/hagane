package x86asm_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cfamily"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/x86asm"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
)

func TestNASM(t *testing.T) {
	g := extracttest.RunAll(t, "testdata", x86asm.Extractor{}, cfamily.Extractor{})
	if len(g.Warnings) != 0 {
		t.Fatalf("warnings: %v", g.Warnings)
	}
	const s = "boot/start.asm::"
	g.WantNodes(t, map[string]string{
		s + "_start":               "function",
		s + "init":                 "function",
		s + "finish":               "label",
		s + "table":                "variable",
		s + "msg":                  "variable",
		s + "SIZE":                 "constant",
		s + "stack_top":            "variable",
		s + "point":                "struct",
		s + "point.x":              "field",
		s + "point.y":              "field",
		"boot/macros.inc::PUSHALL": "macro",
		"boot/macros.inc::saver":   "function",
		"lib/helper.asm::helper":   "function",
		"other/dup.asm::unrelated": "label",
		"dsp/mc.asm::blend":        "function",
		s + "exported_fn":          "function", // declared by the FUNC macro
	})
	for _, k := range []string{s + ".loop", s + "init.loop", "boot/macros.inc::%%skip"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("local label %s is a node", k)
		}
	}
	if n := g.Nodes[s+"_start"]; n.Summary != "Program entry. Sets up the stack." || n.StartLine != 13 || n.EndLine != 20 {
		t.Errorf("_start = %+v", n)
	}
	if n := g.Nodes[s+"msg"]; strings.Contains(n.Signature+n.Summary, "secret") {
		t.Errorf("data value leaked: %+v", n)
	}
	if g.Files == nil || g.Nodes[s+"point.x"].StartLine != 40 {
		t.Errorf("point.x = %+v", g.Nodes[s+"point.x"])
	}
	g.WantEdges(t, map[string]string{
		"boot/start.asm -imports-> boot/macros.inc":                ex,
		s + "_start -calls-> " + s + "init":                        ex,
		s + "_start -calls-> " + s + "finish":                      ex,
		s + "_start -references-> " + s + "table":                  ex,
		s + "_start -references-> " + s + "stack_top":              ex,
		s + "_start -calls-> boot/macros.inc::PUSHALL":             ex,
		"boot/macros.inc::PUSHALL -calls-> boot/macros.inc::saver": ex,
		s + "init -references-> " + s + "point.x":                  ex,
		s + "init -calls-> lib/helper.asm::helper":                 ex,
		s + "table -references-> " + s + "init":                    ex,
		s + "table -references-> " + s + "finish":                  ex,
		s + "point -contains-> " + s + "point.x":                   ex,
		// Through extern to C.
		s + "_start -calls-> kernel/main.c::kmain":                inf,
		"lib/helper.asm::helper -defines-> include/asm.h::helper": inf,
		"lib/helper.asm::helper -calls-> kernel/main.c::kputs":    inf, // [extern kputs]
		// x86inc's cglobal is a function; its body's macros are calls.
		"dsp/mc.asm::blend -calls-> dsp/x86inc.asm::RET": ex,
		"dsp/mc.asm -calls-> dsp/x86inc.asm::INIT_XMM":   ex,
	})
	// Without an extern declaration, a name is not another file's.
	g.NoEdges(t, "other/dup.asm::unrelated -calls-> lib/helper.asm::helper", s+"finish -calls-> "+s+"finish")
}

func TestMASM(t *testing.T) {
	g := extracttest.RunAll(t, "testdata", x86asm.Extractor{}, cfamily.Extractor{})
	const w = "win/game.asm::"
	for _, f := range g.Files {
		if f.Path == "win/game.asm" && f.Language != "masm" || f.Path == "boot/start.asm" && f.Language != "nasm" {
			t.Errorf("%s language %s", f.Path, f.Language)
		}
	}
	g.WantNodes(t, map[string]string{
		w + "Tick":               "function",
		w + "HelperProc":         "function",
		w + "POINT":              "struct",
		w + "POINT.x":            "field",
		w + "origin":             "variable",
		w + "counter":            "variable",
		"win/defs.inc::CLEARREG": "macro",
	})
	for _, k := range []string{w + "local1", w + "Ignored", w + "AfterEnd"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
	n := g.Nodes[w+"Tick"]
	if n.Summary != "Advance the simulation one tick." || n.Signature != "Tick PROC C uses ebx, delta:DWORD" || n.EndLine != 32 {
		t.Errorf("Tick = %+v", n)
	}
	if n := g.Nodes["win/defs.inc::CLEARREG"]; n.EndLine != 6 {
		t.Errorf("CLEARREG = %+v", n)
	}
	g.WantEdges(t, map[string]string{
		"win/game.asm -imports-> win/defs.inc":     ex,
		w + "Tick -references-> " + w + "counter":  ex,
		w + "Tick -references-> " + w + "origin":   ex,
		w + "Tick -calls-> " + w + "HelperProc":    ex, // INVOKE, case-insensitive
		w + "Tick -calls-> win/defs.inc::CLEARREG": ex,
		w + "Tick -calls-> render.c::render":       inf, // _render
		w + "origin -references-> " + w + "POINT":  ex,
	})
}
