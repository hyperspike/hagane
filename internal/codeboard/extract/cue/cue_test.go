package cue

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
)

const ex = codegraph.ProvenanceExtracted

func TestCUE(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", golang.Extractor{}, Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const svc = "deploy/svc/svc.cue::"
	const base = "deploy/base.cue::"
	const lib = "lib/lib.cue::"
	const gen = "cue.mod/gen/example.com/shop/types_go_gen.cue::"
	g.WantNodes(t, map[string]string{
		"deploy/svc:deploy":       "package",
		"deploy:deploy":           "package",
		"lib:lib":                 "package",
		svc + "#Service":          "definition",
		svc + "#Service.port":     "field",
		svc + "#Service.env":      "field",
		svc + "#Service.env.PORT": "field",
		svc + "web":               "field",
		svc + "web.cart":          "field",
		base + "#Port":            "definition",
		base + "replicas":         "field",
		lib + "#Named.name":       "field",
		gen + "#Cart":             "definition",
	})
	for _, k := range []string{svc + "#Service._secret", svc + "#Service.p"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
	if n := g.Nodes[svc+"#Service"]; n.Summary != "#Service is a deployable service." || n.Signature != "struct" {
		t.Errorf("#Service: %+v", n)
	}
	if n := g.Nodes[svc+"#Service.port"]; n.Summary != "port it listens on" {
		t.Errorf("port summary %q", n.Summary)
	}
	if q := g.Nodes["deploy/svc:deploy"].QualifiedName; q != "example.com/infra/deploy/svc:deploy" {
		t.Errorf("package qualified name %q", q)
	}
	// No value leaves the client.
	for k, n := range g.Nodes {
		for _, v := range []string{"hunter2", "8080", "65536", "web\""} {
			if strings.Contains(n.Signature+n.Summary+n.Name, v) {
				t.Errorf("%s carries a value: %+v", k, n)
			}
		}
	}
	g.WantEdges(t, map[string]string{
		"deploy/svc/svc.cue -imports-> lib:lib":                           ex,
		"deploy/svc/svc.cue -imports-> cue.mod/gen/example.com/shop:shop": ex,
		"deploy/svc:deploy -contains-> deploy/svc/svc.cue":                ex,
		// The ancestor directory's files are in the package.
		svc + "#Service.port -references-> " + base + "#Port":     ex,
		svc + "#Service.scale -references-> " + base + "replicas": ex,
		svc + "#Service -inherits-> " + lib + "#Named":            ex,
		svc + "web -inherits-> " + svc + "#Service":               ex,
		svc + "web.cart -references-> " + gen + "#Cart":           ex,
		lib + "#Named -inherits-> " + lib + "#Labels":             ex,
		gen + "#Cart -references-> .::Cart":                       ex,
	})
	// The let and the comprehension variables are not references.
	for k, e := range g.Edges {
		if e.Src == svc+"#Service.env.PORT" || strings.Contains(e.Dst, "::k") || strings.Contains(e.Dst, "::v") {
			t.Errorf("unexpected edge %s", k)
		}
	}
}
