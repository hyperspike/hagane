// Package complexity measures functions for hotspot analysis
// (docs/decisions/code-complexity.md): cyclomatic complexity and the
// deepest nesting of control structures, from the syntax tree alone, so the
// values depend only on the source and extraction stays deterministic.
//
// Go functions are measured from go/ast (Go); tree-sitter languages through
// a per-grammar Rules table (Measure).
package complexity

import (
	"go/ast"
	"go/token"
	"maps"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Measures are one function's.
type Measures struct {
	// Complexity is McCabe's cyclomatic complexity: 1, plus 1 for each
	// branch (if, else if, loop, non-default case, catch, conditional
	// expression) and each short-circuit operator (&&, ||, ??, and, or).
	Complexity int
	// Nesting is the deepest nesting of control structures (if, loop,
	// switch or match, try): 0 for straight-line code, 1 for code inside one
	// if. An else-if chain does not nest.
	Nesting int
}

// Trivial reports whether m is straight-line code, which is left
// unrecorded: a declaration without the attributes has complexity 1 and
// nesting 0.
func (m Measures) Trivial() bool { return m.Complexity <= 1 && m.Nesting == 0 }

// Attrs returns attrs with m's attributes added (a copy: attribute maps are
// shared between nodes), or attrs itself when m is trivial.
func (m Measures) Attrs(attrs map[string]any) map[string]any {
	if m.Trivial() {
		return attrs
	}
	out := make(map[string]any, len(attrs)+2)
	maps.Copy(out, attrs)
	out[codegraph.AttrComplexity] = m.Complexity
	out[codegraph.AttrNesting] = m.Nesting
	return out
}

// Go measures a Go function body. Function literals inside it are not
// counted: a closure is code of its own, as nested functions are in the
// tree-sitter languages.
func Go(body *ast.BlockStmt) Measures {
	m := Measures{Complexity: 1}
	if body != nil {
		ast.Walk(goVisitor{m: &m}, body)
	}
	return m
}

type goVisitor struct {
	m     *Measures
	depth int
}

func (v goVisitor) deeper() goVisitor {
	v.depth++
	v.m.Nesting = max(v.m.Nesting, v.depth)
	return v
}

func (v goVisitor) Visit(n ast.Node) ast.Visitor {
	switch n := n.(type) {
	case *ast.FuncLit:
		return nil
	case *ast.IfStmt:
		v.m.Complexity++
		in := v.deeper()
		for _, c := range []ast.Node{n.Init, n.Cond, n.Body} {
			if c != nil {
				ast.Walk(in, c)
			}
		}
		switch e := n.Else.(type) {
		case nil:
		case *ast.IfStmt:
			ast.Walk(v, e) // else if: the same depth
		default:
			ast.Walk(in, e)
		}
		return nil
	case *ast.ForStmt, *ast.RangeStmt:
		v.m.Complexity++
		return v.deeper()
	case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		return v.deeper()
	case *ast.CaseClause:
		if n.List != nil {
			v.m.Complexity++
		}
	case *ast.CommClause:
		if n.Comm != nil {
			v.m.Complexity++
		}
	case *ast.BinaryExpr:
		if n.Op == token.LAND || n.Op == token.LOR {
			v.m.Complexity++
		}
	}
	return v
}

// Rules describe one tree-sitter grammar's control structures by node kind.
type Rules struct {
	// Functions are the kinds that start a function, method or closure.
	// Each is measured on its own: a nested one does not count toward the
	// function around it.
	Functions map[string]bool
	// Branches each add 1 to complexity.
	Branches map[string]bool
	// Cases each add 1 unless Default reports them a default or wildcard.
	Cases   map[string]bool
	Default func(n ts.Node) bool
	// Operators are the operator tokens (a node's "operator" field) that add
	// 1: short-circuit boolean operators.
	Operators map[string]bool
	// OperatorTokens are kinds whose unnamed children in Operators each
	// add 1, for grammars that give an operator no field (a Bash list's
	// && and ||).
	OperatorTokens map[string]bool
	// Nesting are the kinds that nest the code inside them one level.
	Nesting map[string]bool
	// ElseIf reports whether a nesting node continues an else-if chain
	// (and so does not nest).
	ElseIf func(n ts.Node) bool
}

// Of measures the function whose node is fn.
func (r *Rules) Of(fn ts.Node) Measures {
	m := Measures{Complexity: 1}
	type item struct {
		n     ts.Node
		depth int
	}
	stack := []item{}
	for _, c := range fn.Children() {
		stack = append(stack, item{c, 0})
	}
	for len(stack) > 0 {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		n, depth := it.n, it.depth
		k := n.Kind()
		if r.Functions[k] {
			continue
		}
		switch {
		case r.Branches[k]:
			m.Complexity++
		case r.Cases[k] && (r.Default == nil || !r.Default(n)):
			m.Complexity++
		}
		if r.Operators != nil {
			if op := n.ChildByField("operator"); !op.IsNull() && r.Operators[op.Kind()] {
				m.Complexity++
			}
		}
		if r.OperatorTokens[k] {
			for _, c := range n.Children() {
				if !c.Named() && r.Operators[c.Kind()] {
					m.Complexity++
				}
			}
		}
		if r.Nesting[k] && (r.ElseIf == nil || !r.ElseIf(n)) {
			depth++
			m.Nesting = max(m.Nesting, depth)
		}
		for _, c := range n.Children() {
			stack = append(stack, item{c, depth})
		}
	}
	return m
}

// Measure records the measures of every function in tree on the
// declaration it belongs to: the innermost of defs, other than a type or
// a namespace, whose span (SpanStart to SpanEnd) contains the function's
// node and that no function outside it already measured. A closure inside
// a function, which has no declaration of its own, is therefore not
// recorded anywhere.
func Measure(tree *ts.Tree, r *Rules, defs []*resolve.Def) {
	var cands []*resolve.Def
	for _, d := range defs {
		if !typeLike[d.Kind] && d.SpanEnd > d.SpanStart {
			cands = append(cands, d)
		}
	}
	if len(cands) == 0 {
		return
	}
	done := map[*resolve.Def]bool{}
	tree.Root().Walk(func(n ts.Node) bool {
		if !r.Functions[n.Kind()] {
			return true
		}
		start, end := n.StartByte(), n.EndByte()
		var best *resolve.Def
		for _, d := range cands {
			if d.SpanStart <= start && end <= d.SpanEnd && (best == nil || d.SpanEnd-d.SpanStart < best.SpanEnd-best.SpanStart) {
				best = d
			}
		}
		if best != nil && !done[best] {
			done[best] = true
			best.Attrs = r.Of(n).Attrs(best.Attrs)
		}
		return true
	})
}

// typeLike are declaration kinds that hold functions rather than being one.
var typeLike = map[string]bool{
	"class": true, "interface": true, "struct": true, "enum": true, "trait": true, "impl": true,
	"module": true, "namespace": true, "type": true, "protocol": true, "object": true, "record": true,
	"union": true, "package": true, "file": true, "extension": true, "annotation": true,
}
