package jsondoc

import (
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// isDashboard reports a Grafana dashboard: panels (or the older rows)
// with a schemaVersion,
// alone or under "dashboard" (the HTTP API's and provisioning's form).
func isDashboard(root *value) (*value, bool) {
	if d := root.get("dashboard"); d != nil && d.kind == 'o' {
		root = d
	}
	if (root.get("panels") != nil || root.get("rows") != nil) && root.get("schemaVersion") != nil {
		return root, true
	}
	return nil, false
}

// dashboard adds a node per panel (rows' panels too) that references the
// metrics its Prometheus queries select.
func (d *doc) dashboard(db *value) {
	if t, ok := db.get("title").text(); ok && t != "" {
		d.f.Nodes[0].Summary = clipSummary(t)
	}
	n := 0
	var panels func(v *value, depth int)
	panels = func(v *value, depth int) {
		if v == nil || v.kind != 'a' || depth > 4 {
			return
		}
		for _, p := range v.arr {
			if p.kind != 'o' {
				continue
			}
			panels(p.get("panels"), depth+1) // a row's panels
			targets := p.get("targets")
			if targets == nil || targets.kind != 'a' {
				continue
			}
			n++
			id := strconv.Itoa(n)
			if v := p.get("id"); v != nil && v.kind == 'n' {
				id = v.str
			}
			title, _ := p.get("title").text()
			if title == "" {
				title = "panel " + id
			}
			key := d.rel + "::panels." + id
			if d.has(key) {
				continue
			}
			typ, _ := p.get("type").text()
			d.f.Nodes = append(d.f.Nodes, codegraph.Node{Key: key, Kind: "panel", Name: clipName(title),
				Signature: strings.TrimSpace("panel " + typ), StartLine: p.line, EndLine: p.line})
			d.f.Edges = append(d.f.Edges, codegraph.Edge{Src: d.rel, Dst: key, Kind: "contains",
				Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: p.line})
			for _, t := range targets.arr {
				expr, ok := t.get("expr").text()
				if !ok {
					continue
				}
				for _, m := range extract.PromQLMetrics(expr) {
					d.refs = append(d.refs, extract.Ref{Src: key, Kind: "references", Line: t.line, Metric: m})
				}
			}
		}
	}
	panels(db.get("panels"), 0)
	// Before schema version 16, panels lived in rows.
	if rows := db.get("rows"); rows != nil && rows.kind == 'a' {
		for _, r := range rows.arr {
			panels(r.get("panels"), 1)
		}
	}
}

func (d *doc) has(key string) bool {
	for _, n := range d.f.Nodes {
		if n.Key == key {
			return true
		}
	}
	return false
}

func clipName(s string) string {
	if len(s) > 200 {
		s = s[:200]
	}
	return strings.TrimSpace(s)
}

func clipSummary(s string) string {
	if len(s) > 1000 {
		s = s[:1000]
	}
	return strings.TrimSpace(s)
}
