package diagram_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/diagram"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/markdown"
	"github.com/hyperspike/hagane/internal/codeboard/extract/sql"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
)

func TestDiagrams(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", golang.Extractor{}, sql.Extractor{}, markdown.Extractor{}, diagram.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const dot = "docs/arch.dot::System"
	const mmd = "docs/flow.mmd::diagram1"
	const md = "docs/model.md::"
	g.WantNodes(t, map[string]string{
		dot:                          "diagram",
		dot + "/api":                 "shape",
		dot + "/db":                  "shape",
		dot + "/worker":              "shape", // declared by an edge
		dot + "/cluster_store":       "section",
		mmd:                          "diagram",
		mmd + "/A":                   "shape",
		mmd + "/G":                   "shape",
		mmd + "/Fulfilment":          "section",
		md + "classes/diagram1":      "diagram",
		md + "classes/diagram1/Cart": "shape",
		md + "data/diagram1":         "diagram", // erDiagram
		md + "data/diagram2/C":       "shape",   // sequence participant
		md + "data/diagram3/a":       "shape",   // a dot fence
		md + "data/diagram4/Busy":    "section", // a composite state
		md + "data/diagram4/Working": "shape",
		md + "data/diagram5":         "diagram", // pie: a diagram only
	})
	for k, want := range map[string]string{
		dot + "/api":           "API server",
		dot + "/db":            "Postgres",
		dot + "/cluster_store": "Storage",
		mmd + "/B":             "Payment",
		mmd + "/D":             "Ship",
		mmd + "/Fulfilment":    "Warehouse work",
		md + "data/diagram2/C": "Client",
	} {
		if got := g.Nodes[k].Name; got != want {
			t.Errorf("%s name %q, want %q", k, got, want)
		}
	}
	if n := g.Nodes[dot]; n.Summary != "System overview" || n.Signature != "graphviz" {
		t.Errorf("dot diagram: %+v", n)
	}
	if n := g.Nodes[mmd]; n.Summary != "Checkout flow" || n.Signature != "flowchart" {
		t.Errorf("mermaid diagram: %+v", n)
	}
	if s := g.Nodes[md+"classes/diagram1/Cart"].Signature; s != "+items List; +add(Item item)" {
		t.Errorf("class members %q", s)
	}
	if n := g.Nodes[md+"classes/diagram1"]; n.StartLine != 8 {
		t.Errorf("fence diagram line %d, want 8", n.StartLine)
	}
	g.WantEdges(t, map[string]string{
		// DOT: chains, subgraph operands, clusters, URL, a path label.
		dot + "/api -connects-> " + dot + "/db":              ex,
		dot + "/db -connects-> " + dot + "/cache":            ex,
		dot + "/worker -connects-> " + dot + "/cache":        ex,
		dot + "/cluster_store -contains-> " + dot + "/db":    ex,
		dot + "/api -references-> README.md":                 ex,
		dot + "/internal/store -references-> internal/store": ex,
		// Mermaid flowchart: labelled links, chains, & groups, subgraphs,
		// click.
		mmd + "/A -connects-> " + mmd + "/B":          ex,
		mmd + "/B -connects-> " + mmd + "/C":          ex,
		mmd + "/C -connects-> " + mmd + "/D":          ex,
		mmd + "/C -connects-> " + mmd + "/F":          ex,
		mmd + "/Fulfilment -contains-> " + mmd + "/G": ex,
		mmd + "/A -references-> README.md":            ex,
		// In Markdown: diagrams in their sections; class and entity names
		// matched to corpus types and tables.
		md + "classes -contains-> " + md + "classes/diagram1":                           ex,
		md + "classes/diagram1/SpecialCart -connects-> " + md + "classes/diagram1/Cart": ex,
		md + "classes/diagram1/Cart -references-> .::Cart":                              inf,
		md + "data/diagram1/ORDERS -connects-> " + md + "data/diagram1/LINE_ITEMS":      ex,
		md + "data/diagram2/C -connects-> " + md + "data/diagram2/S":                    ex,
		md + "data/diagram3/a -connects-> " + md + "data/diagram3/b":                    ex,
		md + "data/diagram4/Idle -connects-> " + md + "data/diagram4/Busy":              ex,
	})
	// A one-word label names the one type of that name; flow words and
	// names nothing declares are no edge.
	g.WantEdges(t, map[string]string{mmd + "/A -references-> .::Cart": inf})
	for k, e := range g.Edges {
		if e.Kind == "references" && (e.Src == mmd+"/C" || e.Src == mmd+"/D") {
			t.Errorf("unexpected label edge %s", k)
		}
	}
	// ORDERS matches the SQL table orders.
	found := false
	for k, e := range g.Edges {
		if e.Src == md+"data/diagram1/ORDERS" && e.Kind == "references" && e.Provenance == inf {
			found = true
			_ = k
		}
	}
	if !found {
		t.Error("ER entity not linked to its table")
	}
}
