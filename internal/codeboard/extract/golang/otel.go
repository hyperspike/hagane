package golang

import (
	"go/ast"
	"go/types"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// OpenTelemetry instruments (extract.OTelMetricName): a call of a
// metric.Meter's instrument method, meter.Int64Counter("voucher_conns",
// metric.WithUnit("s")), with a constant name, in a file importing an
// OpenTelemetry package, defines the metric under the name the Prometheus
// exporter gives it. otel is outside the corpus, so the meter is
// recognised by the method name and the file's imports. A constant
// WithNamespace of the Prometheus exporter, anywhere in the corpus,
// prefixes every name; the names are made once every unit is read.

const otelPrefix = "go.opentelemetry.io/otel"

// otelInstruments maps instrument methods to whether they are counters
// (monotonic sums, which the exporter suffixes _total).
var otelInstruments = map[string]bool{
	"Int64Counter": true, "Float64Counter": true, "Int64ObservableCounter": true, "Float64ObservableCounter": true,
	"Int64UpDownCounter": false, "Float64UpDownCounter": false, "Int64ObservableUpDownCounter": false,
	"Float64ObservableUpDownCounter": false, "Int64Histogram": false, "Float64Histogram": false, "Int64Gauge": false,
	"Float64Gauge": false, "Int64ObservableGauge": false, "Float64ObservableGauge": false,
}

type otelDef struct {
	src, name, unit string
	counter         bool
	line            int
}

type otelState struct {
	defs       []otelDef
	namespaces []string
	imports    map[*ast.File]bool
}

func (e *emitter) otelState() *otelState {
	if e.otel == nil {
		e.otel = &otelState{imports: map[*ast.File]bool{}}
	}
	return e.otel
}

// importsOTel reports whether the file holding pos imports an
// OpenTelemetry package.
func (e *emitter) importsOTel(pos ast.Node) bool {
	f := e.fileAt(pos.Pos())
	if f == nil {
		return false
	}
	st := e.otelState()
	if v, ok := st.imports[f]; ok {
		return v
	}
	v := false
	for _, im := range f.Imports {
		if p, err := strconv.Unquote(im.Path.Value); err == nil && (p == otelPrefix || strings.HasPrefix(p, otelPrefix+"/")) {
			v = true
			break
		}
	}
	st.imports[f] = v
	return v
}

// otelInstrument records c when it creates an instrument or sets the
// exporter's namespace, and reports whether it did.
func (e *emitter) otelInstrument(info *types.Info, c *ast.CallExpr, src string) bool {
	sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || len(c.Args) == 0 {
		return false
	}
	counter, isInstrument := otelInstruments[sel.Sel.Name]
	if sel.Sel.Name == "WithNamespace" {
		if id, ok := sel.X.(*ast.Ident); ok && pkgPath(info, id) == otelPrefix+"/exporters/prometheus" {
			if ns, ok := constString(info, c.Args[0]); ok {
				st := e.otelState()
				st.namespaces = append(st.namespaces, ns)
			}
			return true
		}
		return false
	}
	if !isInstrument || !e.importsOTel(c) {
		return false
	}
	name, ok := constString(info, c.Args[0])
	if !ok {
		return false
	}
	unit := ""
	for _, a := range c.Args[1:] {
		if oc, ok := ast.Unparen(a).(*ast.CallExpr); ok && len(oc.Args) == 1 {
			if fn, ok := ast.Unparen(oc.Fun).(*ast.SelectorExpr); ok && fn.Sel.Name == "WithUnit" {
				unit, _ = constString(info, oc.Args[0])
			}
		}
	}
	st := e.otelState()
	st.defs = append(st.defs, otelDef{src: src, name: name, unit: unit, counter: counter, line: e.line(c.Pos())})
	return true
}

// emitOTel defines each instrument's metric, under each namespace the
// corpus sets (none, when it sets none).
func (e *emitter) emitOTel() {
	st := e.otel
	if st == nil {
		return
	}
	nss := st.namespaces
	if len(nss) == 0 {
		nss = []string{""}
	}
	for _, d := range st.defs {
		for _, ns := range nss {
			if n := extract.OTelMetricName(ns, d.name, d.unit, d.counter); n != "" {
				e.define(d.src, n, d.line)
			}
		}
	}
}
