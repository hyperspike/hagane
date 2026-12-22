package golang

import (
	"go/ast"
	"go/types"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// promPackage is client_golang's package of metric constructors.
const promPackage = "github.com/prometheus/client_golang/prometheus"

// metricDefs records the Prometheus metrics n defines: CounterOpts,
// GaugeOpts, HistogramOpts, SummaryOpts (and the Vec forms, which take
// the same options) with constant Namespace, Subsystem and Name;
// NewDesc with a constant name; and BuildFQName. Imports outside the
// corpus are not type-checked, so the package is recognised by its
// import path.
//
// A metric built into a struct field or a package variable (m.requests =
// prometheus.NewCounterVec(...), Metrics{requests: ...}) is defined by
// that field or variable, not by the function that builds it: the code
// recording the metric references the field, so the field joins it to
// the alerts and dashboards that query the metric.
func (e *emitter) metricDefs(info *types.Info, n ast.Node, src string) {
	holders := e.holders(info, n)
	srcs := []string{src}
	fromProm := func(x ast.Expr) (string, bool) {
		sel, ok := ast.Unparen(x).(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return "", false
		}
		pn, ok := info.Uses[id].(*types.PkgName)
		if !ok || pn.Imported().Path() != promPackage {
			return "", false
		}
		return sel.Sel.Name, true
	}
	str := func(x ast.Expr) string {
		s, _ := constString(info, x)
		return s
	}
	visit := e.metricVisitor(fromProm, str, info)
	ast.Inspect(n, func(x ast.Node) bool {
		if x == nil {
			srcs = srcs[:len(srcs)-1]
			return true
		}
		src := srcs[len(srcs)-1]
		if ex, ok := x.(ast.Expr); ok && holders[ex] != "" {
			src = holders[ex]
		}
		if visit(x, src) {
			srcs = append(srcs, src)
			return true
		}
		return false
	})
}

// holders maps each expression n assigns to a struct field or a package
// variable (in an assignment or a struct literal) to that field's or
// variable's key.
func (e *emitter) holders(info *types.Info, n ast.Node) map[ast.Expr]string {
	key := func(x ast.Expr) string {
		var id *ast.Ident
		switch t := ast.Unparen(x).(type) {
		case *ast.Ident:
			id = t
		case *ast.SelectorExpr:
			id = t.Sel
		default:
			return ""
		}
		obj := info.Uses[id]
		if obj == nil {
			obj = info.Defs[id]
		}
		v, ok := obj.(*types.Var)
		if !ok {
			return ""
		}
		k, _ := e.keyOf(v)
		return k
	}
	h := map[ast.Expr]string{}
	ast.Inspect(n, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.CompositeLit:
			t := info.TypeOf(x)
			if t == nil {
				return true
			}
			if p, ok := t.Underlying().(*types.Pointer); ok {
				t = p.Elem()
			}
			if _, ok := t.Underlying().(*types.Struct); !ok {
				return true
			}
			for _, el := range x.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if k := key(kv.Key); k != "" {
						h[kv.Value] = k
					}
				}
			}
		case *ast.AssignStmt:
			if len(x.Lhs) == len(x.Rhs) {
				for i, l := range x.Lhs {
					if k := key(l); k != "" {
						h[x.Rhs[i]] = k
					}
				}
			}
		}
		return true
	})
	return h
}

// metricVisitor is metricDefs's visit of one node, with the key that
// defines what the node builds.
func (e *emitter) metricVisitor(fromProm func(ast.Expr) (string, bool), str func(ast.Expr) string, info *types.Info) func(ast.Node, string) bool {
	return func(x ast.Node, src string) bool {
		switch x := x.(type) {
		case *ast.CompositeLit:
			name, ok := fromProm(x.Type)
			if !ok || !strings.HasSuffix(name, "Opts") {
				return true
			}
			var ns, sub, nm string
			for _, el := range x.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				k, _ := kv.Key.(*ast.Ident)
				if k == nil {
					continue
				}
				switch k.Name {
				case "Namespace":
					ns = str(kv.Value)
				case "Subsystem":
					sub = str(kv.Value)
				case "Name":
					nm = str(kv.Value)
				}
			}
			if nm != "" {
				e.define(src, extract.MetricFQName(ns, sub, nm), e.line(x.Pos()))
			}
		case *ast.CallExpr:
			if e.otelInstrument(info, x, src) {
				return true
			}
			name, ok := fromProm(x.Fun)
			if !ok || len(x.Args) == 0 {
				return true
			}
			switch name {
			case "NewDesc":
				if nm := str(x.Args[0]); nm != "" {
					e.define(src, nm, e.line(x.Pos()))
				}
				return true
			case "BuildFQName":
				if len(x.Args) == 3 {
					if nm := str(x.Args[2]); nm != "" {
						e.define(src, extract.MetricFQName(str(x.Args[0]), str(x.Args[1]), nm), e.line(x.Pos()))
					}
				}
				return false // the name, not three
			}
		}
		return true
	}
}

func (e *emitter) define(src, name string, line int) {
	if extract.MetricName(name) {
		e.metrics = append(e.metrics, extract.Ref{Src: src, Kind: "defines", Line: line, Metric: name})
	}
}
