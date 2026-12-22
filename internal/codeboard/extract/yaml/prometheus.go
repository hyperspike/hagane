package yaml

import (
	"strconv"
	"strings"

	goyaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Prometheus alerting and recording rules: a rule file (groups of rules,
// as Prometheus and promtool load them) or a PrometheusRule object's
// spec.

// isRuleFile reports a Prometheus rule file: groups, each with rules.
func isRuleFile(root *goyaml.Node) bool {
	gs := get(root, "groups")
	if gs == nil || gs.Kind != goyaml.SequenceNode || len(gs.Content) == 0 {
		return false
	}
	for _, g := range items(gs) {
		if get(g, "rules") == nil || strOf(g, "name") == "" {
			return false
		}
	}
	return true
}

// promRules adds an `alert` or `recording_rule` node per rule, under
// parent, keyed prefix + "alert:Name" or "record:name". A recording rule
// defines the metric it records; both reference the metrics their
// expressions select.
func (d *doc) promRules(parent, prefix string, groups *goyaml.Node) {
	for _, g := range items(groups) {
		group := strOf(g, "name")
		for _, r := range items(get(g, "rules")) {
			expr := strOf(r, "expr")
			kind, name := "alert", strOf(r, "alert")
			if name == "" {
				kind, name = "recording_rule", strOf(r, "record")
			}
			if name == "" || strings.ContainsAny(name, "{}") {
				continue
			}
			tag := "alert:"
			if kind == "recording_rule" {
				tag = "record:"
			}
			key := prefix + tag + name
			for i := 2; d.has(key); i++ {
				key = prefix + tag + name + "#" + strconv.Itoa(i)
			}
			sig := kind + " " + name
			if kind == "recording_rule" {
				sig = "record " + name
			}
			if f := strOf(r, "for"); f != "" && kind == "alert" {
				sig += " for " + f
			}
			ann := get(r, "annotations")
			sum := strOf(ann, "summary")
			if sum == "" {
				sum = strOf(ann, "description")
			}
			if !d.child(parent, codegraphNode(key, kind, name, group+"."+name, sig, firstParagraph(sum), r.Line, endLine(r))) {
				continue
			}
			if kind == "recording_rule" {
				d.refs = append(d.refs, extract.Ref{Src: key, Kind: "defines", Line: r.Line, Metric: name})
			}
			line := r.Line
			if e := get(r, "expr"); e != nil {
				line = e.Line
			}
			for _, m := range extract.PromQLMetrics(expr) {
				if m != name {
					d.refs = append(d.refs, extract.Ref{Src: key, Kind: "references", Line: line, Metric: m})
				}
			}
		}
	}
}
