package cfamily

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

func TestFlexBison(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/lexyacc")
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	for _, f := range g.Files {
		want := map[string]string{"src/calc.y": "bison", "src/calc.l": "flex", "src/calc.tab.c": "c"}[f.Path]
		if want != "" && f.Language != want {
			t.Errorf("%s: language %q, want %q", f.Path, f.Language, want)
		}
		if f.Path == "ir/add.ll" {
			t.Errorf("LLVM IR read as Flex")
		}
	}
	g.WantNodes(t, map[string]string{
		"src/calc.y::yyparse":    "function",
		"src/calc.y::input":      ruleKind,
		"src/calc.y::expr":       ruleKind,
		"src/calc.y::term":       ruleKind,
		"src/calc.y::NUMBER":     tokenKind,
		"src/calc.y::PLUS":       tokenKind,
		"src/calc.y::END":        tokenKind,
		"src/calc.y::yyerror":    "function", // the epilogue
		"src/calc.y::yylex":      "function", // a prototype in the prologue
		"src/calc.l::yylex":      "function",
		"src/calc.l::COMMENT":    conditionKind,
		"src/calc.l::NUM":        patternKind,
		"src/calc.l::depth":      "variable",
		"src/calc.l::scan_depth": "function",
	})
	for _, k := range []string{
		"src/calc.y::l",     // a named reference, expr[l]
		"src/calc.y::error", // Bison's error token
		"src/calc.l::count", // a local of yylex
	} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
	for key, want := range map[string]struct {
		sig, summary string
		from, to     int
	}{
		"src/calc.y::input":  {"input: %empty", "A whole input: lines of expressions.", 33, 36},
		"src/calc.y::line":   {`line: expr '\n'`, "", 38, 40},
		"src/calc.y::expr":   {`expr: expr "+" term`, "", 42, 46},
		"src/calc.y::NUMBER": {`%token NUMBER "number"`, "A number literal.", 19, 19},
		"src/calc.l::NUM":    {`NUM {DIGIT}+("."{DIGIT}+)?`, "A decimal number with an optional fraction.", 14, 14},
		"src/calc.l::yylex":  {"int yylex(void)", "The scanner Flex generates from this file's rules.", 16, 32},
	} {
		n := g.Nodes[key]
		if n.Signature != want.sig || n.Summary != want.summary || n.StartLine != want.from || n.EndLine != want.to {
			t.Errorf("%s: %q %q L%d-%d, want %+v", key, n.Signature, n.Summary, n.StartLine, n.EndLine, want)
		}
	}
	g.WantEdges(t, map[string]string{
		// Rules name rules and tokens, a token also by its alias ("+").
		"src/calc.y::input -references-> src/calc.y::line":    ex,
		"src/calc.y::expr -references-> src/calc.y::term":     ex,
		"src/calc.y::expr -references-> src/calc.y::PLUS":     ex,
		"src/calc.y::expr -references-> src/calc.y::MINUS":    ex,
		"src/calc.y::term -references-> src/calc.y::NUMBER":   ex,
		"src/calc.y::yyparse -references-> src/calc.y::input": ex, // %start
		// Actions call C, $$ and $1 notwithstanding.
		"src/calc.y::line -calls-> src/ast.h::node_eval": ex,
		"src/calc.y::expr -calls-> src/ast.h::node_op":   ex,
		"src/calc.y::term -calls-> src/ast.h::node_num":  ex,
		"src/calc.y -calls-> src/ast.h::node_free":       ex, // %destructor
		"src/calc.y -imports-> src/ast.h":                ex,
		// The scanner's rules, through Bison's header, which is not in the
		// corpus: tokens, and the prototype the grammar declares.
		"src/calc.l -imports-> src/calc.y":                    inf,
		"src/calc.l::yylex -references-> src/calc.y::NUMBER":  ex,
		"src/calc.l::yylex -references-> src/calc.y::PLUS":    ex,
		"src/calc.l::yylex -references-> src/calc.y::MINUS":   ex,
		"src/calc.l::yylex -references-> src/calc.y::END":     ex,
		"src/calc.l::yylex -defines-> src/calc.y::yylex":      ex,
		"src/calc.l::yylex -references-> src/calc.l::COMMENT": ex, // BEGIN and <COMMENT>
		"src/calc.l::yylex -references-> src/calc.l::NUM":     ex, // {NUM}
		"src/calc.l::yylex -references-> src/calc.l::depth":   ex,
		"src/calc.l::NUM -references-> src/calc.l::DIGIT":     ex,
		// The parser calls the scanner; C calls the parser.
		"src/calc.y::yyparse -calls-> src/calc.l::yylex": inf,
		"src/main.c -imports-> src/calc.y":               inf,
		"src/main.c::main -calls-> src/calc.y::yyparse":  ex,
		// Bison's output, checked in, is generated from the grammar.
		"src/calc.tab.c -" + extract.GeneratedFrom + "-> src/calc.y": ex,
	})
	g.NoEdges(t, "src/calc.y::expr -references-> src/calc.y::expr")
}

func TestScanGrammarView(t *testing.T) {
	src := "%{\n#include \"a.h\"\n%}\n%token A\n%%\ns: A { $$ = f($1, @2, $<v>3); } ;\n%%\nint f(int a, int b, int c) { return a; }\n"
	g := scanGrammar("p.y", []byte(src))
	view := string(g.view)
	if len(view) != len(src) || strings.Count(view, "\n") != strings.Count(src, "\n") {
		t.Fatalf("view changed length or lines:\n%s", view)
	}
	for _, want := range []string{`#include "a.h"`, "{ __ = f(_1, _2, _   3); }", "int f(int a"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}
	for _, gone := range []string{"%token", "s: A", "%%"} {
		if strings.Contains(view, gone) {
			t.Errorf("view keeps %q:\n%s", gone, view)
		}
	}
	if isGrammar("x.ll", []byte("define i32 @f() {\n  ret i32 0\n}\n")) {
		t.Error("LLVM IR is not Flex")
	}
}
