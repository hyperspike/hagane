package golang

import (
	"go/ast"
	"go/types"
	"strings"

	"vouchersecurity.com/codeboard/internal/extract"
)

// promPackage is client_golang's package of metric constructors.
const promPackage = "github.com/prometheus/client_golang/prometheus"

// metricDefs records the Prometheus metrics n defines: CounterOpts,
// GaugeOpts, HistogramOpts, SummaryOpts (and the Vec forms, which take
// the same options) with constant Namespace, Subsystem and Name;
// NewDesc with a constant name; and BuildFQName. Imports outside the
// corpus are not type-checked, so the package is recognised by its
// import path.
func (e *emitter) metricDefs(info *types.Info, n ast.Node, src string) {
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
	ast.Inspect(n, func(x ast.Node) bool {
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
	})
}

func (e *emitter) define(src, name string, line int) {
	if extract.MetricName(name) {
		e.metrics = append(e.metrics, extract.Ref{Src: src, Kind: "defines", Line: line, Metric: name})
	}
}
