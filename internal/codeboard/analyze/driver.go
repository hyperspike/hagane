// Package analyze runs static analysers inside the Codeboard client, on the
// Go packages the extractor already parsed and type-checked
// (docs/decisions/code-graph-findings.md, option 1). It runs no external
// binary and loads nothing but the commit's files and the standard
// library's types embedded in the binary: other imports from outside the
// repository are empty packages, and diagnostics that touch their unknown
// types are dropped (unknown.go).
package analyze

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"reflect"

	"golang.org/x/tools/go/analysis"
)

// Package is one type-checked package: a library with its in-package
// tests, or an external test package.
type Package struct {
	Fset  *token.FileSet
	Files []*ast.File
	// Paths are the files' repository-relative paths, parallel to Files.
	Paths []string
	Pkg   *types.Package
	Info  *types.Info
}

// Diagnostic is one analyser report.
type Diagnostic struct {
	Analyzer string
	Path     string
	Line     int
	EndLine  int
	Message  string
	pos, end token.Pos
}

// run runs analyzers, and what they require, on one package. Facts live
// for the package only: importing a fact about another package always
// fails, which analysers handle as "nothing known". A panicking analyser
// is reported in warnings and its diagnostics dropped.
func run(p Package, analyzers []*analysis.Analyzer, readFile func(string) ([]byte, error)) ([]Diagnostic, []string) {
	paths := map[*token.File]string{}
	for i, f := range p.Files {
		if tf := p.Fset.File(f.Pos()); tf != nil {
			paths[tf] = p.Paths[i]
		}
	}
	wanted := map[*analysis.Analyzer]bool{}
	for _, a := range analyzers {
		wanted[a] = true
	}
	type factKey struct {
		obj types.Object
		pkg *types.Package
		t   reflect.Type
	}
	facts := map[factKey]analysis.Fact{}
	results := map[*analysis.Analyzer]any{}
	failed := map[*analysis.Analyzer]bool{}
	var diags []Diagnostic
	var warnings []string

	var exec func(a *analysis.Analyzer) bool
	exec = func(a *analysis.Analyzer) (ok bool) {
		if _, done := results[a]; done {
			return true
		}
		if failed[a] {
			return false
		}
		resultOf := map[*analysis.Analyzer]any{}
		for _, req := range a.Requires {
			if !exec(req) {
				failed[a] = true
				return false
			}
			resultOf[req] = results[req]
		}
		var mine []Diagnostic
		factTypes := map[reflect.Type]bool{}
		for _, f := range a.FactTypes {
			factTypes[reflect.TypeOf(f)] = true
		}
		pass := &analysis.Pass{
			Analyzer: a, Fset: p.Fset, Files: p.Files, Pkg: p.Pkg, TypesInfo: p.Info,
			TypesSizes: types.SizesFor("gc", "amd64"), ResultOf: resultOf, ReadFile: readFile,
			Report: func(d analysis.Diagnostic) {
				if !wanted[a] {
					return
				}
				start := p.Fset.Position(d.Pos)
				path, ok := paths[p.Fset.File(d.Pos)]
				if !ok || !start.IsValid() {
					return
				}
				end := start.Line
				if d.End.IsValid() {
					end = max(p.Fset.Position(d.End).Line, start.Line)
				}
				mine = append(mine, Diagnostic{Analyzer: a.Name, Path: path, Line: start.Line, EndLine: end, Message: d.Message,
					pos: d.Pos, end: d.End})
			},
			ImportObjectFact: func(obj types.Object, f analysis.Fact) bool {
				return importFact(facts[factKey{obj: obj, t: reflect.TypeOf(f)}], f)
			},
			ImportPackageFact: func(pkg *types.Package, f analysis.Fact) bool {
				return importFact(facts[factKey{pkg: pkg, t: reflect.TypeOf(f)}], f)
			},
			ExportObjectFact: func(obj types.Object, f analysis.Fact) {
				if obj.Pkg() == p.Pkg {
					facts[factKey{obj: obj, t: reflect.TypeOf(f)}] = f
				}
			},
			ExportPackageFact: func(f analysis.Fact) { facts[factKey{pkg: p.Pkg, t: reflect.TypeOf(f)}] = f },
			AllObjectFacts: func() []analysis.ObjectFact {
				var out []analysis.ObjectFact
				for k, f := range facts {
					if k.obj != nil && factTypes[k.t] {
						out = append(out, analysis.ObjectFact{Object: k.obj, Fact: f})
					}
				}
				return out
			},
			AllPackageFacts: func() []analysis.PackageFact {
				var out []analysis.PackageFact
				for k, f := range facts {
					if k.pkg != nil && factTypes[k.t] {
						out = append(out, analysis.PackageFact{Package: k.pkg, Fact: f})
					}
				}
				return out
			},
		}
		defer func() {
			if r := recover(); r != nil {
				failed[a] = true
				warnings = append(warnings, fmt.Sprintf("%s: analyser %s failed: %v", p.Pkg.Path(), a.Name, r))
				ok = false
			}
		}()
		res, err := a.Run(pass)
		if err != nil {
			failed[a] = true
			warnings = append(warnings, fmt.Sprintf("%s: analyser %s: %v", p.Pkg.Path(), a.Name, err))
			return false
		}
		results[a] = res
		diags = append(diags, mine...)
		return true
	}
	for _, a := range analyzers {
		exec(a)
	}
	return diags, warnings
}

// importFact copies a stored fact into f, which has the same type.
func importFact(stored, f analysis.Fact) bool {
	if stored == nil {
		return false
	}
	reflect.ValueOf(f).Elem().Set(reflect.ValueOf(stored).Elem())
	return true
}
